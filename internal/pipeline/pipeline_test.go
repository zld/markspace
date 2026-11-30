package pipeline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"encoding/json"

	"mediarepair/internal/fixture"
	"mediarepair/internal/model"
	"mediarepair/internal/store"
)

func TestAdvanceOrder(t *testing.T) {
	s := &State{}
	rec := func(st model.Stage) StageRecord { return StageRecord{Stage: st} }
	if err := s.Advance(rec(model.StageTransform)); err == nil {
		t.Fatal("transform before parse accepted")
	}
	if err := s.Advance(rec(model.StageParse)); err != nil {
		t.Fatal(err)
	}
	if err := s.Advance(rec(model.StageValidate)); err == nil {
		t.Fatal("validate before transform accepted")
	}
	if err := s.Advance(rec(model.StageTransform)); err != nil {
		t.Fatal(err)
	}
	// Re-execute parse: truncates later records.
	if err := s.Advance(rec(model.StageParse)); err != nil {
		t.Fatal(err)
	}
	if len(s.Records) != 1 || s.LastValid() != model.StageParse {
		t.Fatalf("records=%+v", s.Records)
	}
}

// buildValidDir writes a valid HLS fixture: two continuous TS segments.
func buildValidDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	seg0 := fixture.MarshalTS([]fixture.TSSample{{PTS: 90000, DTS: 90000}, {PTS: 93600, DTS: 93600}, {PTS: 97200, DTS: 97200}})
	seg1 := fixture.MarshalTS([]fixture.TSSample{{PTS: 100800, DTS: 100800}, {PTS: 104400, DTS: 104400}, {PTS: 108000, DTS: 108000}})
	writeFile(t, dir, "seg0.ts", seg0)
	writeFile(t, dir, "seg1.ts", seg1)
	writeFile(t, dir, "index.m3u8", []byte("#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:0.12,\nseg0.ts\n#EXTINF:0.12,\nseg1.ts\n"))
	return dir
}

// buildBoundaryDir writes a DASH fixture with a forward jump in both
// representations and a wrapping 32-bit reference clock.
func buildBoundaryDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, rep := range []string{"v1", "v2"} {
		s1, err := fixture.MarshalFMP4(fixture.FMP4Params{Timescale: 90000, TrackID: 1, Tfdt: 0, Durations: []uint32{45000, 45000}})
		if err != nil {
			t.Fatal(err)
		}
		s2, err := fixture.MarshalFMP4(fixture.FMP4Params{Timescale: 90000, TrackID: 1, Tfdt: 900000, Durations: []uint32{45000, 45000}})
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, dir, rep+"-1.m4s", s1)
		writeFile(t, dir, rep+"-2.m4s", s2)
	}
	ref, err := fixture.MarshalRTPRef([]uint32{0xfffffff0, 0x00000010, 0x00000030})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "ref.rtp", ref)
	writeFile(t, dir, "index.mpd", []byte(`<MPD type="static"><Period><AdaptationSet>
<Representation id="v1"><SegmentTemplate timescale="90000" media="$RepresentationID$-$Number$.m4s" startNumber="1">
<SegmentTimeline><S t="0" d="90000" r="1"/></SegmentTimeline></SegmentTemplate></Representation>
<Representation id="v2"><SegmentTemplate timescale="90000" media="$RepresentationID$-$Number$.m4s" startNumber="1">
<SegmentTimeline><S t="0" d="90000" r="1"/></SegmentTimeline></SegmentTemplate></Representation>
</AdaptationSet></Period></MPD>`))
	return dir
}

func writeFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func newRunner(t *testing.T, stateDir string) *Runner {
	t.Helper()
	st, err := store.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	return &Runner{
		Store:        st,
		RulesVersion: "v1",
		StageFuncs:   MediaStages(model.Instant{Ticks: 180000, Base: model.Timebase{Num: 1, Den: 90000}}),
	}
}

func runInput(t *testing.T, r *Runner, manifestPath string, stopAfter model.Stage) (*Result, error) {
	t.Helper()
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := &Context{Root: filepath.Dir(manifestPath), ManifestPath: manifestPath}
	return r.Run(store.Digest(data), data, ctx, stopAfter)
}

func TestRunnerValidEndToEnd(t *testing.T) {
	dir := buildValidDir(t)
	r := newRunner(t, filepath.Join(dir, "state"))
	m := filepath.Join(dir, "index.m3u8")

	res, err := runInput(t, r, m, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Ran) != 4 {
		t.Fatalf("ran=%v, want all four stages", res.Ran)
	}
	// Interrupted run: stop after transform.
	r2 := newRunner(t, filepath.Join(dir, "state2"))
	res2, err := runInput(t, r2, m, model.StageTransform)
	if err != nil {
		t.Fatal(err)
	}
	if res2.StoppedAfter != model.StageTransform || len(res2.Ran) != 2 {
		t.Fatalf("res2=%+v", res2)
	}
	// Resume: parse and transform reused, resume point is transform.
	res3, err := runInput(t, r2, m, "")
	if err != nil {
		t.Fatal(err)
	}
	if res3.ResumedFrom != model.StageTransform {
		t.Fatalf("resumed_from=%q, want transform", res3.ResumedFrom)
	}
	if len(res3.Ran) != 2 || res3.Ran[0] != model.StageValidate {
		t.Fatalf("ran=%v", res3.Ran)
	}
	// Re-run: everything reused, no digest differences, same final digest.
	res4, err := runInput(t, r2, m, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res4.Ran) != 0 || res4.DigestDiffs != 0 {
		t.Fatalf("ran=%v diffs=%d", res4.Ran, res4.DigestDiffs)
	}
	if res4.FinalDigest != res3.FinalDigest || res3.FinalDigest != res.FinalDigest {
		t.Fatalf("final digests differ: %s %s %s", res.FinalDigest, res3.FinalDigest, res4.FinalDigest)
	}
}

func TestRunnerBoundaryRepairs(t *testing.T) {
	dir := buildBoundaryDir(t)
	r := newRunner(t, filepath.Join(dir, "state"))
	res, err := runInput(t, r, filepath.Join(dir, "index.mpd"), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Ran) != 4 {
		t.Fatalf("ran=%v", res.Ran)
	}
	// Inspect the transform artifact for jump and wrap repairs.
	to := readTransform(t, res.TaskID, filepath.Join(dir, "state"))
	var jumps, wraps int
	for _, rep := range to.Repairs {
		switch rep.Kind {
		case "jump":
			jumps++
		case "wrap":
			wraps++
		}
	}
	if jumps != 2 || wraps != 1 {
		t.Fatalf("jumps=%d wraps=%d, want 2 and 1", jumps, wraps)
	}
	if to.Jumps != 2 {
		t.Fatalf("reported jumps=%d", to.Jumps)
	}
}

func readTransform(t *testing.T, taskID, stateDir string) *TransformOutput {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(stateDir, "task-"+taskID, "artifacts", "transform.json"))
	if err != nil {
		t.Fatal(err)
	}
	var to TransformOutput
	if err := json.Unmarshal(data, &to); err != nil {
		t.Fatal(err)
	}
	return &to
}

func TestRunnerCorruptCheckpoint(t *testing.T) {
	dir := buildValidDir(t)
	stateDir := filepath.Join(dir, "state")
	r := newRunner(t, stateDir)
	m := filepath.Join(dir, "index.m3u8")
	res, err := runInput(t, r, m, "")
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt the transform artifact: transform must be redone, parse reused.
	p := filepath.Join(stateDir, "task-"+res.TaskID, "artifacts", "transform.json")
	if err := os.WriteFile(p, []byte(`{"corrupt":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	res2, err := runInput(t, r, m, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(res2.Ran) != 3 || res2.Ran[0] != model.StageTransform {
		t.Fatalf("ran=%v, want transform+validate+commit", res2.Ran)
	}
	if res2.ResumedFrom != model.StageParse {
		t.Fatalf("resumed_from=%q", res2.ResumedFrom)
	}
	if res2.FinalDigest != res.FinalDigest {
		t.Fatal("deterministic re-execution changed the final digest")
	}
}

func TestRunnerTruncatedFails(t *testing.T) {
	dir := t.TempDir()
	good := fixture.MarshalTS([]fixture.TSSample{{PTS: 90000, DTS: 90000}})
	writeFile(t, dir, "seg0.ts", good[:len(good)-37]) // truncated
	writeFile(t, dir, "index.m3u8", []byte("#EXTM3U\n#EXTINF:0.04,\nseg0.ts\n"))
	r := newRunner(t, filepath.Join(dir, "state"))
	_, err := runInput(t, r, filepath.Join(dir, "index.m3u8"), "")
	if err == nil {
		t.Fatal("expected failure on truncated segment")
	}
	if !strings.Contains(err.Error(), "offset=") || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("error lacks offset/truncation: %v", err)
	}
	// Checkpoint state must exist (empty records) and no commit artifact.
	if _, serr := os.Stat(filepath.Join(dir, "state")); serr != nil {
		t.Fatal("state dir not preserved")
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "state", "task-*", "output", "*"))
	if len(matches) != 0 {
		t.Fatal("unvalidated manifest was committed")
	}
}
