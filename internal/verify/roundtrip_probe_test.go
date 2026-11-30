package verify_test

import (
	"path/filepath"
	"testing"

	"medialab/internal/fixtures"
	"medialab/internal/manifest"
	"medialab/internal/plan"
	"medialab/internal/verify"
)

func TestRoundTripRateNonDivisibleTimescale(t *testing.T) {
	dir := t.TempDir()
	if _, err := fixtures.Generate(dir); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load(filepath.Join(dir, "v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Force a movie timescale that does not divide the audio track clock.
	m.Files[0].MovieTimescale = 1001
	rep, err := verify.Verify(m, verify.Options{
		ManifestPath: filepath.Join(dir, "v1.json"),
		Metrics:      plan.Metrics{QualityFloor: 0.95, MaxBitrate: 12_000_000, BudgetMs: 300_000},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.RoundTripRate != 1 {
		for _, f := range rep.Failures {
			t.Logf("failure: %v", f)
		}
		t.Fatalf("roundtrip_rate = %.3f", rep.RoundTripRate)
	}
}
