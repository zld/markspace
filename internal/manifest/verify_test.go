package manifest_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"avpipe/internal/config"
	"avpipe/internal/fixture"
	"avpipe/internal/manifest"
	"avpipe/internal/repair"
	"avpipe/internal/scan"
	"avpipe/internal/stream"
)

func built(t *testing.T, c fixture.Case) (dir, outDir string, lim config.Limits) {
	t.Helper()
	dir = t.TempDir()
	if _, err := fixture.Generate(fixture.Options{Case: c, Out: dir}); err != nil {
		t.Fatal(err)
	}
	idx, err := scan.Load(scan.Options{InputDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	rep := repair.Repair(idx)
	lim = config.Limits{TargetCoverage: 0.75, MaxKbps: 900, BudgetMS: 80}
	cfg := config.Derive(idx, rep, lim, config.Measure(idx, rep, 0))
	outDir = manifest.OutputDir(dir)
	if _, err := stream.Run(idx, rep, cfg, lim, stream.Options{OutputDir: outDir}); err != nil {
		t.Fatal(err)
	}
	return dir, outDir, lim
}

func TestVerifyCleanReportsPass(t *testing.T) {
	dir, out, lim := built(t, fixture.CaseDamaged)
	rep, err := manifest.Verify(dir, out, lim.MaxKbps)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if !rep.OK {
		t.Fatalf("clean manifest failed: %v", rep.Failures)
	}
	if len(rep.Checks) < 8 {
		t.Fatalf("only %d checks ran", len(rep.Checks))
	}
}

func TestVerifyDetectsRepairMappingForgery(t *testing.T) {
	dir, out, lim := built(t, fixture.CaseDamaged)
	path := manifest.Path(out)
	blob, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(blob, &m); err != nil {
		t.Fatal(err)
	}
	corr := m["corrections"].([]interface{})
	if len(corr) == 0 {
		t.Fatal("fixture produced no corrections to forge")
	}
	first := corr[0].(map[string]interface{})
	first["offset_ns"] = first["offset_ns"].(float64) + 1
	forged, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, forged, 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := manifest.Verify(dir, out, lim.MaxKbps)
	if err == nil {
		t.Fatal("forged repair mapping was accepted")
	}
	if rep.OK {
		t.Fatal("report claimed OK for forged mapping")
	}
}

func TestVerifyDetectsMissingSampleFile(t *testing.T) {
	dir, out, lim := built(t, fixture.CaseNormal)
	entries, err := os.ReadDir(filepath.Join(out, "samples"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(out, "samples", entries[0].Name())); err != nil {
		t.Fatal(err)
	}
	rep, err := manifest.Verify(dir, out, lim.MaxKbps)
	if err == nil || rep.OK {
		t.Fatal("missing sample file was not detected")
	}
	found := false
	for _, c := range rep.Checks {
		if c.Name == "record_hashes" && !c.OK {
			found = true
		}
	}
	if !found {
		t.Fatal("record_hashes check did not fail")
	}
}

func TestVerifyDetectsChangedInput(t *testing.T) {
	dir, out, lim := built(t, fixture.CaseNormal)
	media := filepath.Join(dir, "media", "track1.mp4")
	blob, err := os.ReadFile(media)
	if err != nil {
		t.Fatal(err)
	}
	blob[len(blob)-1] ^= 0x10
	if err := os.WriteFile(media, blob, 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := manifest.Verify(dir, out, lim.MaxKbps)
	if err == nil || rep.OK {
		t.Fatal("changed input was not detected")
	}
}

func TestVerifyMissingManifest(t *testing.T) {
	dir, out, lim := built(t, fixture.CaseNormal)
	if err := os.Remove(manifest.Path(out)); err != nil {
		t.Fatal(err)
	}
	rep, err := manifest.Verify(dir, out, lim.MaxKbps)
	if err == nil || rep.OK {
		t.Fatal("missing manifest was not detected")
	}
}
