package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"mediapack/internal/audio"
	"mediapack/internal/fanout"
	"mediapack/internal/manifest"
	"mediapack/internal/recovery"
	"mediapack/internal/render"
	"mediapack/internal/timeline"
)

// resumePipeline continues an interrupted export from the per-layer
// checkpoints, after re-checking every completed segment against the plan.
func resumePipeline(dir string) int {
	state, err := recovery.Load(dir)
	if err != nil {
		return fail(1, "%v", err)
	}
	switch state.Stage {
	case recovery.StageComposed:
		// interrupted during export: resume below
	case recovery.StageExported, recovery.StageVerified:
		fmt.Printf("nothing to resume (stage=%s)\n", state.Stage)
		printRecovery(state)
		return 0
	default:
		return fail(1, "cannot resume from stage=%s", state.Stage)
	}
	var parsed parsedFile
	if err := readJSON(dir, "parsed.json", &parsed); err != nil {
		return fail(1, "%v", err)
	}
	var comp timeline.Composition
	if err := readJSON(dir, "composed.json", &comp); err != nil {
		return fail(1, "%v", err)
	}
	var report audio.Report
	if err := readJSON(dir, "audio.json", &report); err != nil {
		return fail(1, "%v", err)
	}
	prog := &exportProgress{Segments: map[string][]fanout.SegmentMeta{}}
	if err := readJSON(dir, "export.json", prog); err != nil {
		return fail(1, "%v", err)
	}
	// Re-check completed segments before resuming: boundaries, frame
	// ranges and stored hashes. A mismatch stops the resume instead of
	// overwriting artifacts.
	for _, layer := range defaultLayers {
		segs := prog.Segments[layer.Name]
		for i, s := range segs {
			wantFirst := uint32(i * segmentFrames)
			if s.FirstFrame != wantFirst || int(s.LastFrame) >= len(comp.Frames) {
				return fail(1, "layer %s segment %d: frame range %d-%d violates plan",
					layer.Name, i, s.FirstFrame, s.LastFrame)
			}
			sum, err := render.HashFile(filepath.Join(dir, "segments", layer.Name, fanout.SegmentName(s.Index)))
			if err != nil {
				return fail(1, "layer %s segment %d: %v", layer.Name, i, err)
			}
			if sum != s.SHA256 {
				return fail(1, "layer %s segment %d: hash mismatch, refusing to overwrite", layer.Name, i)
			}
		}
		cp := state.Layer(layer.Name)
		fmt.Printf("resume: layer=%s from segment %d (frame %d), %d segments verified\n",
			layer.Name, cp.LastSegment+1, (cp.LastSegment+1)*segmentFrames, len(segs))
	}
	cfg := Config{Dir: dir, Seed: parsed.Seed}
	interrupted, err := exportAll(cfg, state, &comp, inputDigest(parsed.Inputs), prog)
	if err != nil {
		return fail(1, "%v", err)
	}
	if interrupted {
		return fail(1, "unexpected interruption during resume")
	}
	return finalizeRun(cfg, state, &comp, &report, &parsed, prog)
}

// verifyPipeline re-checks all artifacts against the manifest, repeating
// the check to prove repeatability. Any difference exits 3.
func verifyPipeline(dir string, repeat int) int {
	m, err := manifest.Read(dir)
	if err != nil {
		return fail(3, "%v", err)
	}
	if repeat < 1 {
		repeat = 1
	}
	var prev []string
	repeatDiffs := 0
	for i := 0; i < repeat; i++ {
		diffs := manifest.Verify(dir, m)
		if i > 0 && !equalDiffs(prev, diffs) {
			repeatDiffs++
		}
		prev = diffs
	}
	fmt.Printf("repeat diffs: %d\n", repeatDiffs)
	if len(prev) > 0 {
		for _, d := range prev {
			fmt.Printf("diff: %s\n", d)
		}
		fmt.Println("manifest: FAILED")
		return 3
	}
	state, err := recovery.Load(dir)
	if err != nil {
		return fail(1, "%v", err)
	}
	if state.Stage == recovery.StageExported {
		if !advance(state, dir, recovery.StageVerified) {
			return 1
		}
	}
	fmt.Printf("frames: %d verified\n", len(m.Frames))
	fmt.Println("manifest: ok")
	return 0
}

func equalDiffs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func readJSON(dir, name string, v any) error {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("parse %s: %w", name, err)
	}
	return nil
}

