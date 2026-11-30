package archive

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
)

// TestResumeEveryStage checks that interrupting after each checkpoint and
// resuming yields the same manifest as an uninterrupted run, and that the
// restored file is byte-identical.
func TestResumeEveryStage(t *testing.T) {
	for _, at := range []Stage{StageScan, StageValidate, StageRestore} {
		t.Run(string(at), func(t *testing.T) {
			cleanDir := t.TempDir()
			cfg := JobConfig{Dir: cleanDir, Seed: 7, Budget: 4096, Scenario: ScenarioFaults, Params: Params{Budget: 4096}}
			clean, err := RunBundle(cfg, []Scenario{ScenarioFaults}, os.Stderr, "")
			if err != nil {
				t.Fatal(err)
			}
			intDir := t.TempDir()
			cfg2 := cfg
			cfg2.Dir = intDir
			if _, err := RunBundle(cfg2, []Scenario{ScenarioFaults}, os.Stderr, at); err != nil {
				t.Fatal(err)
			}
			res, err := RunBundle(cfg2, []Scenario{ScenarioFaults}, os.Stderr, "")
			if err != nil {
				t.Fatal(err)
			}
			if res.Scenarios[0].Result.ManifestSHA != clean.Scenarios[0].Result.ManifestSHA {
				t.Fatalf("manifest mismatch after interrupt at %s", at)
			}
			a := sha256File(t, filepath.Join(cleanDir, "seed7-faults", "restored.bin"))
			b := sha256File(t, filepath.Join(intDir, "seed7-faults", "restored.bin"))
			if a != b {
				t.Fatalf("restored file differs after interrupt at %s", at)
			}
		})
	}
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return HashHex(sum[:])
}

// TestResumeDropsCrashResidue simulates a crash that appended uncommitted
// bytes after the last checkpoint and verifies resume truncates them.
func TestResumeDropsCrashResidue(t *testing.T) {
	dir := t.TempDir()
	cfg := JobConfig{Dir: dir, Seed: 7, Budget: 4096, Scenario: ScenarioFaults, Params: Params{Budget: 4096}}
	if _, err := RunBundle(cfg, []Scenario{ScenarioFaults}, os.Stderr, StageRestore); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "seed7-faults", "restored.bin")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("CRASH-RESIDUE")); err != nil {
		t.Fatal(err)
	}
	f.Close()

	res, err := RunBundle(cfg, []Scenario{ScenarioFaults}, os.Stderr, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Scenarios[0].Result.RestoreStats.Bytes != before.Size() {
		t.Fatalf("residue not dropped: bytes=%d want %d",
			res.Scenarios[0].Result.RestoreStats.Bytes, before.Size())
	}
	after, _ := os.Stat(path)
	if after.Size() != before.Size() {
		t.Fatalf("file size=%d want %d", after.Size(), before.Size())
	}
}

// TestTightBudgetResume verifies deferred intervals stay deferred and the
// manifest matches after a resume.
func TestTightBudgetResume(t *testing.T) {
	cleanDir := t.TempDir()
	cfg := JobConfig{Dir: cleanDir, Seed: 7, Budget: 4096, Scenario: ScenarioTight, Params: Params{Budget: 4096}}
	clean, err := RunBundle(cfg, []Scenario{ScenarioTight}, os.Stderr, "")
	if err != nil {
		t.Fatal(err)
	}
	intDir := t.TempDir()
	cfg2 := cfg
	cfg2.Dir = intDir
	if _, err := RunBundle(cfg2, []Scenario{ScenarioTight}, os.Stderr, StageValidate); err != nil {
		t.Fatal(err)
	}
	res, err := RunBundle(cfg2, []Scenario{ScenarioTight}, os.Stderr, "")
	if err != nil {
		t.Fatal(err)
	}
	if clean.Scenarios[0].Result.ManifestSHA != res.Scenarios[0].Result.ManifestSHA {
		t.Fatal("tight scenario manifest mismatch after resume")
	}
	if res.Scenarios[0].Result.RestoreStats.Deferred == 0 {
		t.Fatal("deferrals lost across resume")
	}
}
