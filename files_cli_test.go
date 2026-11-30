package archive

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLocalFilesMatchGeneratedManifest(t *testing.T) {
	// Writing a scenario to disk and archiving it through LoadFiles must
	// produce the same manifest as the in-memory demo.
	genDir := t.TempDir()
	b, err := RunBundle(JobConfig{Dir: genDir, Seed: 7, Budget: 4096, Scenario: ScenarioFaults,
		Params: Params{Budget: 4096}}, []Scenario{ScenarioFaults}, os.Stderr, "")
	if err != nil {
		t.Fatal(err)
	}
	fixDir := t.TempDir()
	mp, rp, err := WriteFixtureFiles(fixDir, 7, ScenarioFaults, false)
	if err != nil {
		t.Fatal(err)
	}
	files, err := LoadFiles(mp, rp)
	if err != nil {
		t.Fatal(err)
	}
	localDir := t.TempDir()
	lb, err := RunBundleWithFiles(JobConfig{Dir: localDir, Seed: 7, Budget: 4096, Scenario: ScenarioFaults,
		Params: Params{Budget: 4096}}, []Scenario{ScenarioFaults}, map[Scenario]Files{ScenarioFaults: files}, os.Stderr, "")
	if err != nil {
		t.Fatal(err)
	}
	if b.Scenarios[0].Result.ManifestSHA != lb.Scenarios[0].Result.ManifestSHA {
		t.Fatalf("local-file manifest %s != generated %s",
			lb.Scenarios[0].Result.ManifestSHA, b.Scenarios[0].Result.ManifestSHA)
	}
	if b.SHA256 != lb.SHA256 {
		t.Fatal("bundle digest differs for identical bytes")
	}
}

func TestWriteFixtureFilesRefusesOverwrite(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := WriteFixtureFiles(dir, 7, ScenarioNormal, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteFixtureFiles(dir, 7, ScenarioNormal, false); err == nil {
		t.Fatal("overwrite without --force was allowed")
	}
	if _, _, err := WriteFixtureFiles(dir, 7, ScenarioNormal, true); err != nil {
		t.Fatalf("forced overwrite failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "media.mkv")); err != nil {
		t.Fatal(err)
	}
}
