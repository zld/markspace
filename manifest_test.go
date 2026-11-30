package archive

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func runScenario(t *testing.T, seed int64, sc Scenario, budget int64, interrupt Stage) (*BundleResult, JobConfig) {
	t.Helper()
	dir := t.TempDir()
	cfg := JobConfig{Dir: dir, Seed: seed, Budget: budget, Scenario: sc,
		Params: Params{Budget: budget}, InterruptAfter: interrupt}
	b, err := RunBundle(cfg, []Scenario{sc}, os.Stderr, interrupt)
	if err != nil {
		t.Fatal(err)
	}
	return b, cfg
}

func TestManifestByteIdentical(t *testing.T) {
	for _, sc := range AllScenarios {
		t.Run(string(sc), func(t *testing.T) {
			a, _ := runScenario(t, 7, sc, 4096, "")
			b, _ := runScenario(t, 7, sc, 4096, "")
			ma := a.Scenarios[0].Result.ManifestRaw
			mb := b.Scenarios[0].Result.ManifestRaw
			if !bytes.Equal(ma, mb) {
				t.Fatalf("manifest bytes differ between identical runs")
			}
			if a.SHA256 != b.SHA256 {
				t.Fatalf("bundle digest differs: %s vs %s", a.SHA256, b.SHA256)
			}
		})
	}
}

func TestResumeMatchesCleanRun(t *testing.T) {
	clean, _ := runScenario(t, 7, ScenarioFaults, 4096, "")
	dir := t.TempDir()
	cfg := JobConfig{Dir: dir, Seed: 7, Budget: 4096, Scenario: ScenarioFaults, Params: Params{Budget: 4096}}
	if _, err := RunBundle(cfg, []Scenario{ScenarioFaults}, os.Stderr, StageRestore); err != nil {
		t.Fatal(err)
	}
	resumed, err := RunBundle(cfg, []Scenario{ScenarioFaults}, os.Stderr, "")
	if err != nil {
		t.Fatal(err)
	}
	if clean.Scenarios[0].Result.ManifestSHA != resumed.Scenarios[0].Result.ManifestSHA {
		t.Fatalf("resume manifest %s != clean %s",
			resumed.Scenarios[0].Result.ManifestSHA, clean.Scenarios[0].Result.ManifestSHA)
	}
	if clean.SHA256 != resumed.SHA256 {
		t.Fatalf("bundle digest mismatch after resume")
	}
	// The resumed run must not have appended any cluster twice.
	first := clean.Scenarios[0].Result.RestoreStats
	second := resumed.Scenarios[0].Result.RestoreStats
	if first.SHA256 != second.SHA256 || first.Bytes != second.Bytes {
		t.Fatalf("restored output differs: %+v vs %+v", first, second)
	}
}

func TestFaultScenarioReportsTwoKinds(t *testing.T) {
	b, _ := runScenario(t, 7, ScenarioFaults, 4096, "")
	r := b.Scenarios[0].Result
	kinds := map[ErrorCode]bool{}
	for _, a := range r.Manifest.Anomalies {
		kinds[a.Code] = true
	}
	if len(kinds) < 2 {
		t.Fatalf("expected at least two anomaly kinds, got %v", kinds)
	}
	if !kinds[CodeChecksumMismatch] || !kinds[CodeRTPMissingBurst] {
		t.Fatalf("expected checksum and RTP burst, got %v", kinds)
	}
}

func TestNormalScenarioRestoresWithoutFailures(t *testing.T) {
	b, _ := runScenario(t, 7, ScenarioNormal, 4096, "")
	r := b.Scenarios[0].Result
	if r.RestoreStats.Restored == 0 || r.RestoreStats.Failed != 0 {
		t.Fatalf("normal scenario restored=%d failed=%d", r.RestoreStats.Restored, r.RestoreStats.Failed)
	}
	if b.Code != ExitOK {
		t.Fatalf("normal bundle code=%d", b.Code)
	}
}

func TestCorruptScenarioExitCode(t *testing.T) {
	b, _ := runScenario(t, 7, ScenarioFaults, 4096, "")
	if b.Code != ExitCorrupt {
		t.Fatalf("corrupt bundle code=%d want %d", b.Code, ExitCorrupt)
	}
}

func TestTightBudgetDefersAndRecordsShortfall(t *testing.T) {
	b, _ := runScenario(t, 7, ScenarioTight, 4096, "")
	r := b.Scenarios[0].Result
	if r.RestoreStats.Deferred == 0 {
		t.Fatal("tight scenario did not defer")
	}
	if r.Manifest.Summary.BudgetSpent > r.Manifest.Summary.BudgetEstimated {
		t.Fatal("spent exceeds estimate")
	}
	found := false
	for _, a := range r.Manifest.Anomalies {
		if a.Code == CodeBudgetDeferred && strings.Contains(a.Actual, "shortfall") {
			found = true
		}
	}
	if !found {
		t.Fatal("deferred anomaly lacks shortfall")
	}
}

func TestManifestEntriesSorted(t *testing.T) {
	b, _ := runScenario(t, 7, ScenarioFaults, 4096, "")
	entries := b.Scenarios[0].Result.Manifest.Entries
	for i := 1; i < len(entries); i++ {
		if entries[i].Interval.Start < entries[i-1].Interval.Start {
			t.Fatalf("entries not sorted at %d", i)
		}
		if entries[i].Interval.Start == entries[i-1].Interval.Start &&
			entries[i].Interval.End < entries[i-1].Interval.End {
			t.Fatalf("entries not sorted by end at %d", i)
		}
	}
}
