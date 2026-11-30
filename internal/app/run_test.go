package app

import (
	"path/filepath"
	"testing"

	"mediad/internal/synth"
)

func TestRunCleanHasNoAnomalies(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "clean")
	m, err := Run(synth.CaseClean, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if m.AnomalyCount != 0 {
		t.Fatalf("clean anomalies = %d, want 0", m.AnomalyCount)
	}
	if m.FirstRawOffset != -1 {
		t.Fatalf("clean first offset = %d, want -1", m.FirstRawOffset)
	}
	if m.LossUnrecovered != 0 {
		t.Fatal("clean case has no loss")
	}
	if m.RecoverMillis >= 2000 {
		t.Fatalf("recovery took %d ms, must be < 2000", m.RecoverMillis)
	}
	if len(m.FullChecksum) != 64 {
		t.Fatal("full checksum must be a SHA-256 hex string")
	}
}

func TestRunCorruptMetricsAndRecovery(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "corrupt")
	m, err := Run(synth.CaseCorrupt, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if m.AnomalyCount == 0 {
		t.Fatal("corrupt case must report anomalies")
	}
	if m.FirstRawOffset < 0 {
		t.Fatal("corrupt case must have a first raw offset")
	}
	if m.LocalizationErr != 0 {
		t.Fatalf("localization error = %d, must be 0 bytes", m.LocalizationErr)
	}
	if m.LossUnrecovered == 0 {
		t.Fatal("packet loss must remain explicit and unrecovered")
	}
	if len(m.RecoveredRanges) == 0 {
		t.Fatal("a corrupt loss-free fragment should be recovered")
	}
	for _, r := range m.RecoveredRanges {
		if r[1] <= r[0] {
			t.Fatalf("recovered range invalid: %v", r)
		}
	}
	if m.RecoverMillis >= 2000 {
		t.Fatalf("recovery took %d ms, must be < 2000", m.RecoverMillis)
	}
	// At least one fragment checksum exists and is a SHA-256.
	if len(m.FragmentChecksum) == 0 {
		t.Fatal("no fragment checksums produced")
	}
	for idx, c := range m.FragmentChecksum {
		if len(c) != 64 {
			t.Fatalf("fragment %d checksum not SHA-256", idx)
		}
	}
}

func TestResumeDoesNotReprocessAndStaysConsistent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "corrupt")
	first, err := Run(synth.CaseCorrupt, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := PersistChecksum(dir, first.FullChecksum); err != nil {
		t.Fatal(err)
	}
	// Resume reuses the checkpoint; full checksum must stay identical.
	second, err := Run(synth.CaseCorrupt, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if second.FullChecksum != first.FullChecksum {
		t.Fatalf("resume changed checksum:\n first=%s\nsecond=%s",
			first.FullChecksum, second.FullChecksum)
	}
}

func TestVerifyRecomputesIdenticalChecksum(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "corrupt")
	m, err := Run(synth.CaseCorrupt, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := PersistChecksum(dir, m.FullChecksum); err != nil {
		t.Fatal(err)
	}
	indep, err := Verify(synth.CaseCorrupt, dir)
	if err != nil {
		t.Fatalf("independent verify must match: %v", err)
	}
	if indep.FullChecksum != m.FullChecksum {
		t.Fatal("verify checksum differs from recovery output")
	}
}

func TestVerifyDetectsMismatch(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "corrupt")
	m, err := Run(synth.CaseCorrupt, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	_ = m
	if err := PersistChecksum(dir, "deadbeef"); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(synth.CaseCorrupt, dir); err == nil {
		t.Fatal("verify must fail on a mismatched checksum")
	}
}

func TestDeterministicFullChecksum(t *testing.T) {
	a, err := Run(synth.CaseCorrupt, filepath.Join(t.TempDir(), "a"), false)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Run(synth.CaseCorrupt, filepath.Join(t.TempDir(), "b"), false)
	if err != nil {
		t.Fatal(err)
	}
	if a.FullChecksum != b.FullChecksum {
		t.Fatal("identical inputs must yield identical full checksums")
	}
}
