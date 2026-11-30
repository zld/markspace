package pipeline

import (
	"path/filepath"
	"testing"

	"streamcheck/fixture"
)

func inputsFor(layout *fixture.Layout) []RenditionInput {
	var in []RenditionInput
	for _, s := range layout.Renditions {
		in = append(in, RenditionInput{
			ID: s.ID, Width: s.Width, Height: s.Height,
			VideoStartSeq: fixture.VideoStartSeq,
			AudioStartSeq: fixture.AudioStartSeq,
			VideoSSRC:     s.SSRC,
		})
	}
	return in
}

func TestPipelineNormal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "normal")
	layout, err := fixture.Generate(dir, fixture.CaseNormal)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Run(Config{
		InputDir: dir, Renditions: inputsFor(layout),
		Window: fixture.ReorderWindow, Stats: layout.Stats(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Manifest == nil || res.Manifest.SegmentCount != 3 {
		t.Fatalf("segment count wrong: %+v", res.Manifest)
	}
	if len(res.Manifest.RenditionIDs) != 2 {
		t.Fatal("expected two renditions")
	}
	if res.Manifest.AlignmentError != 0 {
		t.Fatalf("alignment error = %d, want 0", res.Manifest.AlignmentError)
	}
	if res.Report.FatalErrors != 0 {
		t.Fatalf("normal case has fatal errors: %d", res.Report.FatalErrors)
	}
	if res.Manifest.Stats.FrameHash == "" || res.Manifest.Stats.SegmentHash == "" {
		t.Fatal("stats hashes missing")
	}
}

func TestPipelineDeterministic(t *testing.T) {
	base := t.TempDir()
	dir1 := filepath.Join(base, "run1")
	l1, _ := fixture.Generate(dir1, fixture.CaseNormal)
	r1, err := Run(Config{InputDir: dir1, Renditions: inputsFor(l1), Window: fixture.ReorderWindow, Stats: l1.Stats()})
	if err != nil {
		t.Fatal(err)
	}
	dir2 := filepath.Join(base, "run2")
	l2, _ := fixture.Generate(dir2, fixture.CaseNormal)
	r2, err := Run(Config{InputDir: dir2, Renditions: inputsFor(l2), Window: fixture.ReorderWindow, Stats: l2.Stats()})
	if err != nil {
		t.Fatal(err)
	}
	if r1.Manifest.Stats.FrameHash != r2.Manifest.Stats.FrameHash ||
		r1.Manifest.Stats.SegmentHash != r2.Manifest.Stats.SegmentHash {
		t.Fatal("hashes differ across identical runs")
	}
}

func TestPipelineDamagedRecovers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "damaged")
	layout, err := fixture.Generate(dir, fixture.CaseDamaged)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Run(Config{
		InputDir: dir, Renditions: inputsFor(layout),
		Window: fixture.ReorderWindow, Stats: layout.Stats(),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Recoverable segments still produced despite the injected damage.
	if res.Manifest == nil || res.Manifest.SegmentCount != 3 {
		t.Fatalf("recovered segment count wrong: %+v", res.Manifest)
	}
	if res.Report.FatalErrors != 0 {
		t.Fatalf("damaged case must stay recoverable, fatal=%d", res.Report.FatalErrors)
	}
	if len(res.Report.Gaps) == 0 {
		t.Fatal("expected RTP gap records")
	}
	// Original error records survive: emsg, ambiguity and gap all present.
	ops := map[string]bool{}
	for _, e := range res.ErrorBag.All() {
		ops[e.Op] = true
	}
	for _, want := range []string{"emsg", "unwrap"} {
		if !ops[want] {
			t.Fatalf("damaged run missing %s error record", want)
		}
	}
}

func TestPipelineFatalDriftRejects(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fatal")
	layout, err := fixture.Generate(dir, fixture.CaseFatal)
	if err != nil {
		t.Fatal(err)
	}
	res, err := Run(Config{
		InputDir: dir, Renditions: inputsFor(layout),
		Window: fixture.ReorderWindow, Stats: layout.Stats(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Report.FatalErrors == 0 {
		t.Fatal("excessive drift must produce fatal errors")
	}
	if !res.Report.Pass {
		return // expected
	}
	t.Fatal("report must not pass under fatal drift")
}
