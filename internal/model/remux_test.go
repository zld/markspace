package model_test

import (
	"os"
	"path/filepath"
	"testing"

	"mediakernel/internal/fixture"
	"mediakernel/internal/model"
)

func remuxGood(t *testing.T, targetTS uint32) (*model.RemuxResult, map[string]string, string) {
	t.Helper()
	paths := generateFixtures(t)
	tracks, _, err := model.Demux(paths[fixture.GoodFile])
	if err != nil {
		t.Fatal(err)
	}
	spec, err := model.LoadMapping(paths[fixture.MapFile])
	if err != nil {
		t.Fatal(err)
	}
	if targetTS != 0 {
		spec.TargetTimescale = targetTS
	}
	mapped, err := model.ValidateMapping(spec, tracks)
	if err != nil {
		t.Fatalf("validate: %+v", err)
	}
	outPath := filepath.Join(t.TempDir(), "out", "result.mov")
	res, err := model.Remux(paths[fixture.GoodFile], mapped, spec, outPath)
	if err != nil {
		t.Fatalf("remux: %+v", err)
	}
	return res, paths, outPath
}

func TestRemuxByteIdentityAndTiming(t *testing.T) {
	res, _, outPath := remuxGood(t, 90000)
	if res.ByteError != 0 {
		t.Fatalf("byte error must be zero, got %d", res.ByteError)
	}
	if len(res.Samples) != 8 {
		t.Fatalf("want 8 sample rows, got %d", len(res.Samples))
	}
	if len(res.Tracks) != 2 {
		t.Fatalf("want 2 track rows, got %d", len(res.Tracks))
	}
	// same-timescale remux must have zero timing error
	if res.MaxTimeErrorTicks != 0 {
		t.Fatalf("same timescale timing error must be 0, got %d", res.MaxTimeErrorTicks)
	}
	for _, r := range res.Samples {
		if r.InputBytes != r.OutputBytes || r.ByteError != 0 {
			t.Fatalf("sample byte mismatch: %+v", r)
		}
		if len(r.SampleSHA256) != 64 {
			t.Fatalf("missing sample hash: %+v", r)
		}
	}
	if len(res.OutputSHA) != 64 || res.OutputSize <= 0 {
		t.Fatalf("bad output digest: %+v", res)
	}
	// output is a valid, re-demuxable file with the target track ids
	outTracks, _, err := model.Demux(outPath)
	if err != nil {
		t.Fatalf("re-demux output: %+v", err)
	}
	ids := map[uint32]bool{}
	for _, tr := range outTracks {
		ids[tr.TrackID] = true
		if len(tr.Samples) != 4 {
			t.Fatalf("output track %d has %d samples", tr.TrackID, len(tr.Samples))
		}
	}
	if !ids[101] || !ids[102] {
		t.Fatalf("target track ids missing: %v", ids)
	}
	// negative composition offset survives remux
	if outTracks[0].Samples[1].PTSOffset == 0 {
		t.Fatal("negative ctts was lost in remux")
	}
}

func TestRemuxCrossTimescaleBoundedError(t *testing.T) {
	// 48kHz target from a 90kHz video: error never exceeds one target tick
	res, _, _ := remuxGood(t, 48000)
	if res.MaxTimeErrorTicks > 1 {
		t.Fatalf("timing error %d exceeds one target tick", res.MaxTimeErrorTicks)
	}
	if res.ByteError != 0 {
		t.Fatalf("byte error must stay zero across timescale change: %d", res.ByteError)
	}
}

func TestRemuxDeterministicOutput(t *testing.T) {
	res1, paths, out1 := remuxGood(t, 90000)
	tracks, _, err := model.Demux(paths[fixture.GoodFile])
	if err != nil {
		t.Fatal(err)
	}
	spec, _ := model.LoadMapping(paths[fixture.MapFile])
	mapped, _ := model.ValidateMapping(spec, tracks)
	out2 := filepath.Join(t.TempDir(), "result2.mov")
	res2, err := model.Remux(paths[fixture.GoodFile], mapped, spec, out2)
	if err != nil {
		t.Fatal(err)
	}
	if res1.OutputSHA != res2.OutputSHA {
		t.Fatalf("non-deterministic output: %s vs %s", res1.OutputSHA, res2.OutputSHA)
	}
	b1, _ := os.ReadFile(out1)
	b2, _ := os.ReadFile(out2)
	if string(b1) != string(b2) {
		t.Fatal("remuxed bytes differ between identical runs")
	}
}

func TestRemuxDerivedKeyStable(t *testing.T) {
	_, paths, _ := remuxGood(t, 90000)
	tracks, sum, err := model.Demux(paths[fixture.GoodFile])
	if err != nil {
		t.Fatal(err)
	}
	spec, _ := model.LoadMapping(paths[fixture.MapFile])
	mapped, _ := model.ValidateMapping(spec, tracks)
	cfg := struct {
		Timescale uint32 `json:"target_timescale"`
	}{spec.TargetTimescale}
	_ = mapped
	k1 := model.DerivedKey(*sum, spec.Rules, cfg)
	k2 := model.DerivedKey(*sum, spec.Rules, cfg)
	if k1 != k2 {
		t.Fatal("derived key must be stable across runs")
	}
}

func TestRemuxRejectsPathTraversal(t *testing.T) {
	paths := generateFixtures(t)
	tracks, _, _ := model.Demux(paths[fixture.GoodFile])
	spec, _ := model.LoadMapping(paths[fixture.MapFile])
	mapped, _ := model.ValidateMapping(spec, tracks)
	// raw, un-cleaned path keeps the parent-reference segment
	evil := t.TempDir() + string(os.PathSeparator) + "sub" + string(os.PathSeparator) +
		".." + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "escape.mov"
	if _, err := model.Remux(paths[fixture.GoodFile], mapped, spec, evil); err == nil {
		t.Fatal("expected path traversal rejection")
	} else if model.AsFault(err).Code != model.CodePathTraversal {
		t.Fatalf("want E_PATH_TRAVERSAL, got %v", err)
	}
}

func TestRemuxTempCleanupOnFailure(t *testing.T) {
	// pointing at a non-existent source must leave no temp artifacts behind
	dir := t.TempDir()
	paths := generateFixtures(t)
	tracks, _, _ := model.Demux(paths[fixture.GoodFile])
	spec, _ := model.LoadMapping(paths[fixture.MapFile])
	mapped, _ := model.ValidateMapping(spec, tracks)
	out := filepath.Join(dir, "sub", "r.mov")
	_, err := model.Remux(filepath.Join(dir, "missing.mov"), mapped, spec, out)
	if model.AsFault(err) == nil || model.AsFault(err).Code != model.CodeIO {
		t.Fatalf("want E_IO, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub")); !os.IsNotExist(err) {
		t.Fatal("no output directory or temp files should remain after failure")
	}
}
