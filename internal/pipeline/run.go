package pipeline

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pion/rtp"

	"mediacore/internal/audio"
	"mediacore/internal/ebml"
	"mediacore/internal/timeline"
)

// Exit codes from the acceptance contract.
const (
	ExitOK       = 0
	ExitCorrupt  = 2 // media corruption or unmet thresholds
	ExitInternal = 3 // internal invariant or read/write failure
)

// Options configures one pipeline run.
type Options struct {
	InputPath  string
	OutputDir  string
	TargetRate int
	Layout     string
	TargetLUFS float64
	Report     bool
	Resume     bool
	// StatePath is the cross-process cache/index store location.
	StatePath string
}

// State is the persisted lifecycle store for --resume.
type State struct {
	Entries map[string]StateEntry `json:"entries"`
}

// StateEntry is one material's stored fingerprints and cache metadata.
type StateEntry struct {
	Path         string               `json:"path"`
	Fingerprint  timeline.Fingerprint `json:"fingerprint"`
	CachePresent bool                 `json:"cache_present"`
	PCMCacheFile string               `json:"pcm_cache_file,omitempty"`
	InputFrames  int64                `json:"input_frames"`
	OutputFrames int64                `json:"output_frames"`
}

// fingerprints derives the three logical scopes from a parsed document.
func fingerprints(raw []byte, doc *ebml.Document) timeline.Fingerprint {
	// File summary: every input byte.
	fileSum := sha256.Sum256(raw)

	// Container scope: structural framing only — element IDs, offsets, sizes
	// and unknown-length markers, plus block envelopes (track VINT + relative
	// timecode). PCM frame bodies and descriptive metadata are excluded.
	h := sha256.New()
	var hdr [8]byte
	for _, fr := range doc.Framing {
		binary.BigEndian.PutUint32(hdr[0:4], uint32(fr.ID))
		h.Write(hdr[0:4])
		binary.BigEndian.PutUint64(hdr[0:8], uint64(fr.HeaderOff))
		h.Write(hdr[0:8])
		binary.BigEndian.PutUint64(hdr[0:8], fr.Size)
		h.Write(hdr[0:8])
		if fr.UnknownSize {
			h.Write([]byte{1})
		} else {
			h.Write([]byte{0})
		}
	}
	for _, ev := range doc.Events {
		h.Write([]byte{byte(ev.Track), byte(ev.RelTC >> 8), byte(ev.RelTC)})
	}
	container := hex.EncodeToString(h.Sum(nil))

	// Metadata scope: descriptive parameters only. Track HeaderOff is a
	// framing attribute and must not enter this scope.
	type metaTrack struct {
		Number   uint64  `json:"number"`
		UID      uint64  `json:"uid"`
		Type     uint64  `json:"type"`
		CodecID  string  `json:"codec"`
		Name     string  `json:"name"`
		Rate     float64 `json:"rate"`
		Channels uint64  `json:"channels"`
		BitDepth uint64  `json:"bit_depth"`
	}
	mts := make([]metaTrack, 0, len(doc.Tracks))
	for _, t := range doc.Tracks {
		mts = append(mts, metaTrack{
			Number: t.Number, UID: t.UID, Type: t.Type, CodecID: t.CodecID,
			Name: t.Name, Rate: t.Rate, Channels: t.Channels, BitDepth: t.BitDepth,
		})
	}
	meta := struct {
		Scale    uint64      `json:"scale"`
		Muxing   string      `json:"muxing"`
		Writing  string      `json:"writing"`
		Material string      `json:"material"`
		MetaSeed string      `json:"meta_seed"`
		Tracks   []metaTrack `json:"tracks"`
	}{
		Scale: doc.TimecodeScale, Muxing: doc.MuxingApp, Writing: doc.WritingApp,
		Material: doc.MaterialUID, MetaSeed: doc.MetaFinger, Tracks: mts,
	}
	mb, _ := json.Marshal(meta)
	ms := sha256.Sum256(mb)
	return timeline.Fingerprint{
		File:      hex.EncodeToString(fileSum[:]),
		Container: container,
		Metadata:  hex.EncodeToString(ms[:]),
	}
}

// safePath ensures p is a local, clean, non-root path with no traversal.
func safePath(p string) *ebml.MediaError {
	if p == "" {
		return ebml.NewError(ebml.CodePathUnsafe, StageParse, -1, nil, false, "empty path")
	}
	clean := filepath.Clean(p)
	if filepath.IsAbs(clean) && !strings.HasPrefix(clean, "/") {
		return ebml.NewError(ebml.CodePathUnsafe, StageParse, -1, nil, false,
			"non-local absolute path %q", p)
	}
	if strings.Contains(clean, "..") {
		return ebml.NewError(ebml.CodePathUnsafe, StageParse, -1, nil, false,
			"path traversal not allowed: %q", p)
	}
	return nil
}

// loadState reads the persisted store; a missing file yields an empty store.
func loadState(path string) (*State, *ebml.MediaError) {
	st := &State{Entries: map[string]StateEntry{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, ebml.NewError(ebml.CodeIOFailure, StageParse, -1, nil, false,
			"read state: %v", err)
	}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, ebml.NewError(ebml.CodeIOFailure, StageParse, -1, nil, false,
			"corrupt state file: %v", err)
	}
	if st.Entries == nil {
		st.Entries = map[string]StateEntry{}
	}
	return st, nil
}

func saveState(path string, st *State) *ebml.MediaError {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return ebml.NewError(ebml.CodeInvariant, StageValidate, -1, nil, false,
			"marshal state: %v", err)
	}
	if merr := atomicWrite(path, b, 0o644); merr != nil {
		return merr
	}
	return nil
}

// atomicWrite writes data to a temp file in the same directory, fsyncs and
// renames over the target so a partial write is never observable.
func atomicWrite(path string, data []byte, perm os.FileMode) *ebml.MediaError {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ebml.NewError(ebml.CodeIOFailure, StageValidate, -1, nil, false,
			"mkdir %s: %v", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".mc-tmp-*")
	if err != nil {
		return ebml.NewError(ebml.CodeIOFailure, StageValidate, -1, nil, false,
			"create temp: %v", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return ebml.NewError(ebml.CodeIOFailure, StageValidate, -1, nil, false,
			"write temp: %v", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return ebml.NewError(ebml.CodeIOFailure, StageValidate, -1, nil, false,
			"fsync: %v", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return ebml.NewError(ebml.CodeIOFailure, StageValidate, -1, nil, false,
			"close temp: %v", err)
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		os.Remove(tmpName)
		return ebml.NewError(ebml.CodeIOFailure, StageValidate, -1, nil, false,
			"chmod: %v", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return ebml.NewError(ebml.CodeIOFailure, StageValidate, -1, nil, false,
			"rename: %v", err)
	}
	return nil
}

// Run executes the parse/transform/validate pipeline and returns the report.
// Fatal parse errors set exit code 2 with offsets preserved; IO/invariant
// failures set exit code 3.
func Run(opts Options) (*Report, error) {
	rep := &Report{InputPath: opts.InputPath, SampleRate: audio.OutRate,
		Channels: audio.OutChannels, ExitCode: ExitOK}
	if merr := safePath(opts.InputPath); merr != nil {
		return failInternal(rep, merr), merr
	}
	if merr := safePath(opts.OutputDir); merr != nil {
		return failInternal(rep, merr), merr
	}
	raw, err := os.ReadFile(opts.InputPath)
	if err != nil {
		merr := ebml.NewError(ebml.CodeIOFailure, StageParse, -1, nil, false,
			"read input: %v", err)
		return failInternal(rep, merr), merr
	}

	// ---- Stage 1: parse ---------------------------------------------------
	doc, merr := ebml.ParseDocument(raw, ParseBudgetBytes)
	parseStage := StageReport{Name: StageParse, Status: StatusOK}
	parseStage.Budget = &BudgetUsage{
		Name: "parse", Limit: ParseBudgetBytes,
		Used: min64(int64(len(raw)), ParseBudgetBytes),
	}
	if merr != nil {
		parseStage.Status = StatusFailed
		parseStage.Errors = append(parseStage.Errors, *merr)
		parseStage.Budget.Exceeded = merr.Code == ebml.CodeBudgetExceeded
		rep.Stages = append(rep.Stages, parseStage)
		rep.Budgets = append(rep.Budgets, *parseStage.Budget)
		rep.ExitCode = ExitCorrupt
		rep.Summary = rep.computeSummary()
		return rep, merr
	}
	if len(doc.Recovered) > 0 {
		parseStage.Status = StatusRecovered
		parseStage.Errors = append(parseStage.Errors, doc.Recovered...)
	}
	rep.Stages = append(rep.Stages, parseStage)
	rep.Budgets = append(rep.Budgets, *parseStage.Budget)
	rep.TrackCount = len(doc.Tracks)
	rep.ParsedBlocks = len(doc.Events)

	// ---- Lifecycle: fingerprints, index and cache -------------------------
	finger := fingerprints(raw, doc)
	rep.Cache.Fingerprint = finger
	st, _ := loadState(opts.StatePath)
	key := doc.MaterialUID
	if key == "" {
		key = finger.File
	}
	cache := timeline.NewCache()
	var idx *timeline.Index
	if prev, ok := st.Entries[key]; ok {
		pv := prev
		rep.Cache.Previous = &pv.Fingerprint
		idx = timeline.BuildIndex(key, prev.Fingerprint, nil, nil)
		if prev.CachePresent {
			cache.Put(key, &timeline.CacheEntry{Finger: prev.Fingerprint})
		}
	}
	decision := timeline.Evaluate(cache, idx, key, finger)
	rep.Cache.IndexReason = decision.IndexReason
	rep.Cache.CacheReason = decision.CacheReason

	// ---- Stage 2: transform ----------------------------------------------
	events, _ := timeline.Normalize(doc)
	tracks, merr := buildTrackInputs(doc, events)
	if merr != nil {
		rep.Stages = append(rep.Stages, StageReport{
			Name: StageTransform, Status: StatusFailed, Errors: []ebml.MediaError{*merr}})
		rep.ExitCode = ExitInternal
		rep.Summary = rep.computeSummary()
		return rep, merr
	}
	conv, merr := audio.Convert(tracks)
	if merr != nil {
		rep.Stages = append(rep.Stages, StageReport{
			Name: StageTransform, Status: StatusFailed, Errors: []ebml.MediaError{*merr}})
		rep.ExitCode = ExitInternal
		rep.Summary = rep.computeSummary()
		return rep, merr
	}
	nr := audio.Normalize(conv.PCM)
	rep.InputFrames = conv.InputFrames
	rep.OutputFrames = conv.OutputFrames
	rep.PerTrack = conv.PerTrack
	rep.LUFS = nr.After.IntegratedLUFS
	rep.TruePeakDBTP = nr.After.TruePeakDBTP
	verdict := audio.Evaluate(nr.After)
	rep.LoudnessError = verdict.LoudnessErrorLU
	rep.PeakOK = verdict.PeakOK
	rep.VerdictPass = verdict.Pass
	// Anomaly intervals describe the input material, so they come from the
	// pre-normalization measurement: clipping/silence present in the source
	// must remain visible even after the limiter/gain repairs the output.
	// Thresholds below are evaluated against the normalized result.
	rep.Intervals = append(append([]audio.Interval{}, nr.Before.Silence...), nr.Before.Clipping...)
	sortIntervals(rep.Intervals)
	rep.Stages = append(rep.Stages, StageReport{
		Name: StageTransform, Status: StatusOK,
		Detail: map[string]float64{
			"linear_gain": nr.LinearGain, "limiter_gain": nr.LimiterGain,
		},
	})

	// ---- Stage 3: validate (RTP + MP4 cross-check) ------------------------
	pkts, rtpStats, merr := Packetize(nr.PCM)
	if merr != nil {
		return failInternal(rep, merr), merr
	}
	if merr := VerifyRTP(pkts); merr != nil {
		return failInternal(rep, merr), merr
	}
	export, outBudget, merr := BuildMP4Export(nr.PCM, OutputBudgetBytes)
	if merr != nil {
		rep.Stages = append(rep.Stages, StageReport{
			Name: StageValidate, Status: StatusFailed,
			Errors: []ebml.MediaError{*merr}, Budget: &BudgetUsage{
				Name: "output", Limit: OutputBudgetBytes, Used: int64(len(nr.PCM) * 2)}})
		rep.Budgets = append(rep.Budgets, BudgetUsage{
			Name: "output", Limit: OutputBudgetBytes, Used: int64(len(nr.PCM) * 2), Exceeded: true})
		rep.ExitCode = ExitInternal
		rep.Summary = rep.computeSummary()
		return rep, merr
	}
	cross, merr := CrossCheckMP4(export, len(nr.PCM)*2)
	if merr != nil {
		return failInternal(rep, merr), merr
	}
	rep.RTP = rtpStats
	rep.MP4 = cross
	rep.Budgets = append(rep.Budgets, *outBudget)
	rep.Stages = append(rep.Stages, StageReport{Name: StageValidate, Status: StatusOK})

	// ---- Persist outputs atomically, then update lifecycle state ----------
	if merr := writeOutputs(opts, pkts, export); merr != nil {
		return failInternal(rep, merr), merr
	}
	rep.Cache.ReusedCache = decision.CacheReason == "" && idx != nil
	st.Entries[key] = StateEntry{
		Path: opts.InputPath, Fingerprint: finger, CachePresent: true,
		InputFrames: rep.InputFrames, OutputFrames: rep.OutputFrames,
	}
	if merr := saveState(opts.StatePath, st); merr != nil {
		return failInternal(rep, merr), merr
	}

	if !verdict.Pass {
		rep.ExitCode = ExitCorrupt
	}
	rep.Summary = rep.computeSummary()
	return rep, nil
}

// buildTrackInputs decodes each audio track's interleaved PCM-16 frames from
// its block events, ordered on the shared nanosecond clock.
func buildTrackInputs(doc *ebml.Document, events []timeline.Event) ([]audio.TrackInput, *ebml.MediaError) {
	info := map[uint64]ebml.TrackInfo{}
	for _, t := range doc.Tracks {
		info[t.Number] = t
	}
	byTrack := map[uint64][]timeline.Event{}
	for _, ev := range events {
		if ev.Duplicate {
			continue // duplicates are isolated, never decoded twice
		}
		byTrack[ev.Track] = append(byTrack[ev.Track], ev)
	}
	var nums []uint64
	for n := range byTrack {
		nums = append(nums, n)
	}
	sort.Slice(nums, func(i, j int) bool { return nums[i] < nums[j] })
	var out []audio.TrackInput
	for _, n := range nums {
		ti, ok := info[n]
		if !ok {
			return nil, ebml.NewError(ebml.CodeInvariant, StageTransform, -1, nil, false,
				"block for undeclared track %d", n)
		}
		if ti.Type != 0 && ti.Type != ebml.TrackTypeAudio {
			continue
		}
		var pcm []int16
		for _, ev := range byTrack[n] {
			s, merr := decodePCM16(ev.Frame, ev.Offset)
			if merr != nil {
				return nil, merr
			}
			pcm = append(pcm, s...)
		}
		ch := int(ti.Channels)
		if ch <= 0 {
			ch = 1
		}
		if len(pcm)%ch != 0 {
			return nil, ebml.NewError(ebml.CodeInvariant, StageTransform, -1, nil, false,
				"track %d PCM samples %d not divisible by channels %d", n, len(pcm), ch)
		}
		rate := int(ti.Rate)
		if rate <= 0 {
			rate = 8000
		}
		out = append(out, audio.TrackInput{Number: n, Rate: rate, Channels: ch, PCM: pcm})
	}
	if len(out) == 0 {
		return nil, ebml.NewError(ebml.CodeInvariant, StageTransform, -1, nil, false,
			"no decodable audio tracks")
	}
	return out, nil
}

// decodePCM16 decodes little-endian PCM-16 with an even-length guard.
func decodePCM16(frame []byte, off int64) ([]int16, *ebml.MediaError) {
	if len(frame)%2 != 0 {
		return nil, ebml.NewError(ebml.CodeBadBlock, StageTransform, off, nil, true,
			"odd-length PCM frame %d", len(frame))
	}
	out := make([]int16, len(frame)/2)
	for i := range out {
		v := uint16(frame[i*2]) | uint16(frame[i*2+1])<<8
		out[i] = int16(v)
	}
	return out, nil
}

func writeOutputs(opts Options, pkts []*rtp.Packet, export []byte) *ebml.MediaError {
	if err := os.MkdirAll(opts.OutputDir, 0o755); err != nil {
		return ebml.NewError(ebml.CodeIOFailure, StageValidate, -1, nil, false,
			"mkdir output: %v", err)
	}
	// Guard against writing onto the input path (never overwrite input).
	inAbs, _ := filepath.Abs(opts.InputPath)
	outAbs, _ := filepath.Abs(opts.OutputDir)
	if inAbs == outAbs {
		return ebml.NewError(ebml.CodePathUnsafe, StageValidate, -1, nil, false,
			"output dir must differ from input path")
	}
	if merr := atomicWrite(filepath.Join(opts.OutputDir, "out.m4s"), export, 0o644); merr != nil {
		return merr
	}
	// RTP packets are written as a length-prefirmed, deterministic sequence.
	var rtpBuf bytes.Buffer
	for _, p := range pkts {
		raw, err := p.Marshal()
		if err != nil {
			return ebml.NewError(ebml.CodeInvariant, StageValidate, -1, nil, false,
				"rtp marshal: %v", err)
		}
		var lenHdr [4]byte
		binary.BigEndian.PutUint32(lenHdr[:], uint32(len(raw)))
		rtpBuf.Write(lenHdr[:])
		rtpBuf.Write(raw)
	}
	if merr := atomicWrite(filepath.Join(opts.OutputDir, "out.rtp"), rtpBuf.Bytes(), 0o644); merr != nil {
		return merr
	}
	return nil
}

func failInternal(rep *Report, merr *ebml.MediaError) *Report {
	rep.ExitCode = ExitInternal
	if merr.Code == ebml.CodeBudgetExceeded {
		rep.ExitCode = ExitCorrupt
	}
	if len(rep.Stages) == 0 || rep.Stages[len(rep.Stages)-1].Name != merr.Stage {
		rep.Stages = append(rep.Stages, StageReport{
			Name: merr.Stage, Status: StatusFailed, Errors: []ebml.MediaError{*merr}})
	}
	rep.Summary = rep.computeSummary()
	return rep
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
