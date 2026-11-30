package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math/rand"
	"os"
	"path/filepath"

	"mediapack/internal/audio"
	"mediapack/internal/fanout"
	"mediapack/internal/ingest"
	"mediapack/internal/manifest"
	"mediapack/internal/recovery"
	"mediapack/internal/render"
	"mediapack/internal/timeline"
)

// defaultLayers are the bitrate representation layers of the demo pack.
var defaultLayers = []fanout.Layer{
	{Name: "low", Bitrate: 400_000},
	{Name: "high", Bitrate: 1_500_000},
}

// segmentFrames is the number of composed frames per segment.
const segmentFrames = 4

// parsedFile is persisted after the parse stage so resume can rebuild the
// exact same plan.
type parsedFile struct {
	Seed   uint64              `json:"seed"`
	Inputs []manifest.Input    `json:"inputs"`
	Tracks []*ingest.TrackMeta `json:"tracks"`
}

// exportProgress persists per-layer segment metadata across interruption.
type exportProgress struct {
	Segments map[string][]fanout.SegmentMeta `json:"segments"`
}

// runPipeline executes demo: generate -> parse -> compose -> export ->
// manifest. A parse failure on corrupt input exits 2 without touching any
// previously verified artifact.
func runPipeline(cfg Config) int {
	if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
		return fail(1, "create output dir: %v", err)
	}
	state, err := recovery.Load(cfg.Dir)
	if err != nil {
		return fail(1, "%v", err)
	}
	if state.Stage != recovery.StageCreated {
		return rerunPipeline(cfg, state)
	}
	inputs, err := generateInputs(cfg.Dir, cfg.Corrupt)
	if err != nil {
		return fail(1, "generate inputs: %v", err)
	}
	parsed := &parsedFile{Seed: cfg.Seed}
	for _, rel := range inputs {
		f, err := parseOne(cfg.Dir, rel)
		if err != nil {
			return fail(2, "%v", err) // corrupt input: offset + path in message
		}
		sum, err := render.HashFile(filepath.Join(cfg.Dir, rel))
		if err != nil {
			return fail(1, "%v", err)
		}
		parsed.Inputs = append(parsed.Inputs, manifest.Input{File: rel, SHA256: sum})
		parsed.Tracks = append(parsed.Tracks, f.Tracks...)
	}
	if err := writeJSON(cfg.Dir, "parsed.json", parsed); err != nil {
		return fail(1, "%v", err)
	}
	if !advance(state, cfg.Dir, recovery.StageParsed) {
		return 1
	}
	comp, err := timeline.Compose(parsed.Tracks)
	if err != nil {
		return fail(1, "%v", err)
	}
	report := audio.Normalize(parsed.Tracks)
	if err := writeJSON(cfg.Dir, "composed.json", comp); err != nil {
		return fail(1, "%v", err)
	}
	if err := writeJSON(cfg.Dir, "audio.json", report); err != nil {
		return fail(1, "%v", err)
	}
	if !advance(state, cfg.Dir, recovery.StageComposed) {
		return 1
	}
	for _, line := range report.Summary() {
		fmt.Println(line)
	}
	fmt.Printf("composed: frames=%d endTick=%d maxAlignErr=%d/1000 tick\n",
		len(comp.Frames), comp.EndTick, comp.MaxAlignErr.Permille())

	prog := &exportProgress{Segments: map[string][]fanout.SegmentMeta{}}
	interrupted, err := exportAll(cfg, state, comp, inputDigest(parsed.Inputs), prog)
	if err != nil {
		return fail(1, "%v", err)
	}
	if interrupted {
		fmt.Printf("interrupted after %d layer-segments (stage=%s)\n", cfg.InterruptAfter, state.Stage)
		printRecovery(state)
		return 0
	}
	return finalizeRun(cfg, state, comp, report, parsed, prog)
}

// exportAll runs the segment export loop for every layer on the shared
// tick clock, checkpointing after each layer-segment. It returns true when
// cfg.InterruptAfter cut the run short.
func exportAll(cfg Config, state *recovery.State, comp *timeline.Composition, digest string, prog *exportProgress) (bool, error) {
	frames := comp.Frames
	numSegs := (len(frames) + segmentFrames - 1) / segmentFrames
	completed := 0
	for seg := 0; seg < numSegs; seg++ {
		from := seg * segmentFrames
		to := from + segmentFrames
		if to > len(frames) {
			to = len(frames)
		}
		for _, layer := range defaultLayers {
			if state.Layer(layer.Name).LastSegment >= seg {
				continue // already completed before the interruption
			}
			metas, err := render.ExportRange(filepath.Join(cfg.Dir, "frames"),
				cfg.Seed, digest, frames, from, to)
			if err != nil {
				return false, err
			}
			payload := encodeSegmentPayload(metas)
			rng := rand.New(rand.NewSource(segSeed(cfg.Seed, layer.Name, seg)))
			out, dups, gaps, packets, err := fanout.Transfer(layer, uint32(seg),
				frames[from].Tick, payload, rng, 0)
			if err != nil {
				return false, err
			}
			sum := sha256.Sum256(out)
			meta := fanout.SegmentMeta{
				Layer: layer.Name, Index: uint32(seg),
				FirstFrame: uint32(from), LastFrame: uint32(to - 1),
				StartTick: frames[from].Tick, EndTick: frames[to-1].Tick,
				Packets: packets, Duplicates: dups, Gaps: gaps,
				SHA256: hex.EncodeToString(sum[:]),
			}
			segDir := filepath.Join(cfg.Dir, "segments", layer.Name)
			if err := os.MkdirAll(segDir, 0o755); err != nil {
				return false, err
			}
			if err := atomicWrite(filepath.Join(segDir, fanout.SegmentName(uint32(seg))), out); err != nil {
				return false, err
			}
			prog.Segments[layer.Name] = append(prog.Segments[layer.Name], meta)
			if err := writeJSON(cfg.Dir, "export.json", prog); err != nil {
				return false, err
			}
			state.SetLayer(layer.Name, recovery.LayerCheckpoint{LastSegment: seg, LastFrame: to - 1})
			if err := state.Save(cfg.Dir); err != nil {
				return false, err
			}
			fmt.Printf("export: layer=%s seg=%d frames=%d-%d tick=%d packets=%d dups=%d gaps=%d\n",
				layer.Name, seg, from, to-1, frames[from].Tick, packets, dups, len(gaps))
			completed++
			if cfg.InterruptAfter > 0 && completed >= cfg.InterruptAfter {
				return true, nil
			}
		}
	}
	return false, nil
}

// finalizeRun writes the manifest and moves to the exported stage.
func finalizeRun(cfg Config, state *recovery.State, comp *timeline.Composition, report *audio.Report, parsed *parsedFile, prog *exportProgress) int {
	metas, err := render.ExportRange(filepath.Join(cfg.Dir, "frames"),
		cfg.Seed, inputDigest(parsed.Inputs), comp.Frames, 0, len(comp.Frames))
	if err != nil {
		return fail(1, "%v", err)
	}
	m := &manifest.Manifest{
		Version: 1, Seed: cfg.Seed, PixelFormat: render.PixelFormat,
		Inputs: parsed.Inputs, Frames: metas, Segments: prog.Segments,
		Audio: report, Recovery: state.Layers, MaxAlignErr: comp.MaxAlignErr,
	}
	m.Finalize()
	if err := manifest.Write(cfg.Dir, m); err != nil {
		return fail(1, "%v", err)
	}
	if !advance(state, cfg.Dir, recovery.StageExported) {
		return 1
	}
	fmt.Printf("frames: %d exported (%s %dx%d)\n", len(metas), render.PixelFormat, render.Width, render.Height)
	printRecovery(state)
	fmt.Printf("manifest sha256: %s\n", m.Digest)
	return 0
}

// rerunPipeline handles a demo re-run over an initialized directory. The
// re-run must reproduce the verified artifacts exactly: inputs are
// re-parsed and compared against the manifest, export is idempotent, and
// the rebuilt manifest digest must match. Corrupt input exits 2 before
// anything is overwritten.
func rerunPipeline(cfg Config, state *recovery.State) int {
	old, err := manifest.Read(cfg.Dir)
	if err != nil {
		return fail(1, "stage=%s but no readable manifest; use resume", state.Stage)
	}
	inputs, err := generateInputs(cfg.Dir, cfg.Corrupt)
	if err != nil {
		return fail(1, "generate inputs: %v", err)
	}
	parsed := &parsedFile{Seed: cfg.Seed}
	for _, rel := range inputs {
		f, err := parseOne(cfg.Dir, rel)
		if err != nil {
			return fail(2, "%v", err) // corrupt input: verified artifacts untouched
		}
		sum, err := render.HashFile(filepath.Join(cfg.Dir, rel))
		if err != nil {
			return fail(1, "%v", err)
		}
		parsed.Inputs = append(parsed.Inputs, manifest.Input{File: rel, SHA256: sum})
		parsed.Tracks = append(parsed.Tracks, f.Tracks...)
	}
	if len(parsed.Inputs) != len(old.Inputs) {
		return fail(1, "input set changed; refusing to overwrite verified artifacts")
	}
	for i := range parsed.Inputs {
		if parsed.Inputs[i] != old.Inputs[i] {
			return fail(1, "input %s changed; refusing to overwrite verified artifacts", old.Inputs[i].File)
		}
	}
	comp, err := timeline.Compose(parsed.Tracks)
	if err != nil {
		return fail(1, "%v", err)
	}
	prog := &exportProgress{Segments: map[string][]fanout.SegmentMeta{}}
	if _, err := exportAll(Config{Dir: cfg.Dir, Seed: cfg.Seed}, state, comp, inputDigest(parsed.Inputs), prog); err != nil {
		return fail(1, "%v", err)
	}
	report := audio.Normalize(parsed.Tracks)
	metas, err := render.ExportRange(filepath.Join(cfg.Dir, "frames"),
		cfg.Seed, inputDigest(parsed.Inputs), comp.Frames, 0, len(comp.Frames))
	if err != nil {
		return fail(1, "%v", err)
	}
	m := &manifest.Manifest{
		Version: 1, Seed: cfg.Seed, PixelFormat: render.PixelFormat,
		Inputs: parsed.Inputs, Frames: metas, Segments: old.Segments,
		Audio: report, Recovery: state.Layers, MaxAlignErr: comp.MaxAlignErr,
	}
	m.Finalize()
	if m.Digest != old.Digest {
		return fail(1, "re-run digest %s != verified %s", m.Digest, old.Digest)
	}
	fmt.Printf("re-run: inputs, frames and manifest identical (stage=%s)\n", state.Stage)
	fmt.Printf("manifest sha256: %s\n", m.Digest)
	return 0
}

// parseOne parses one generated input by extension. Track file references
// are stored relative to the output directory so manifests stay
// location-independent and reproducible.
func parseOne(dir, rel string) (*ingest.File, error) {
	path := filepath.Join(dir, rel)
	var f *ingest.File
	var err error
	switch filepath.Ext(rel) {
	case ".mp4":
		f, err = ingest.ParseMP4(path)
	case ".mxf":
		f, err = ingest.ParseMXF(path)
	default:
		return nil, fmt.Errorf("unknown input type %s", rel)
	}
	if err != nil {
		return nil, err
	}
	for _, t := range f.Tracks {
		t.File = rel
	}
	return f, nil
}

// encodeSegmentPayload serializes frame metas: seq(4) tick(8) track(4) hash(32).
func encodeSegmentPayload(metas []render.FrameMeta) []byte {
	out := make([]byte, 0, len(metas)*48)
	var hdr [16]byte
	for _, fm := range metas {
		binary.BigEndian.PutUint32(hdr[0:4], fm.Seq)
		binary.BigEndian.PutUint64(hdr[4:12], fm.Tick)
		binary.BigEndian.PutUint32(hdr[12:16], fm.TrackID)
		sum, _ := hex.DecodeString(fm.SHA256)
		out = append(out, hdr[:]...)
		out = append(out, sum...)
	}
	return out
}

// segSeed derives the deterministic transport seed of one layer-segment.
func segSeed(seed uint64, layer string, seg int) int64 {
	h := fnv.New64a()
	h.Write([]byte(layer))
	return int64(seed^h.Sum64()) + int64(seg)*7919
}

// inputDigest folds all input hashes into one digest.
func inputDigest(inputs []manifest.Input) string {
	h := sha256.New()
	for _, in := range inputs {
		h.Write([]byte(in.SHA256))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func advance(state *recovery.State, dir string, to recovery.Stage) bool {
	from := state.Stage
	if err := state.Advance(to); err != nil {
		fail(1, "%v", err)
		return false
	}
	if err := state.Save(dir); err != nil {
		fail(1, "%v", err)
		return false
	}
	fmt.Printf("stage: %s -> %s\n", from, to)
	return true
}

func printRecovery(state *recovery.State) {
	for _, layer := range defaultLayers {
		cp := state.Layer(layer.Name)
		fmt.Printf("recover: layer=%s lastSegment=%d lastFrame=%d\n",
			layer.Name, cp.LastSegment, cp.LastFrame)
	}
}

func writeJSON(dir, name string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(dir, name), data)
}

func atomicWrite(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func fail(code int, format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "error: "+format+"\n", args...)
	return code
}
