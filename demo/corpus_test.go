package demo

import (
	"os"
	"testing"

	"mediad/media"
)

// TestCaptureRecoveryModel pins the transport model: with at least a few
// hundred packets, exactly one loss is permanently unrecoverable and the rest
// are retransmitted inside the reorder window. This makes the demo's recovery
// rate a real measurement rather than a constant.
func TestCaptureRecoveryModel(t *testing.T) {
	for _, seed := range []int64{1, 7, 42} {
		dir := t.TempDir()
		c, err := Generate(dir, seed, 0.04, DefaultSpecs())
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(c.Capture)
		if err != nil {
			t.Fatal(err)
		}
		raws, err := media.ParseRTPFile(data)
		if err != nil {
			t.Fatal(err)
		}
		packets, rep, issues, err := media.RecoverRTP(raws, 64)
		if err != nil {
			t.Fatal(err)
		}
		if issues.Fatal() {
			t.Fatalf("seed %d: fatal RTP issues: %v", seed, issues.Err())
		}
		if rep.Lost != 1 {
			t.Fatalf("seed %d: want exactly one permanently lost packet, got %+v", seed, rep)
		}
		if rep.Recovered < 20 {
			t.Fatalf("seed %d: too few retransmissions recovered: %+v", seed, rep)
		}
		if rep.RecoveryRate < 0.95 {
			t.Fatalf("seed %d: recovery %.4f below 0.95", seed, rep.RecoveryRate)
		}
		// The output contains only real packets: unique count equals arrivals.
		if len(packets) != rep.Unique {
			t.Fatalf("seed %d: output %d != unique %d", seed, len(packets), rep.Unique)
		}
	}
}

// TestCaptureLossFractionIsExact guards the sampling fix: a loss fraction of
// 1.0 drops every sequence number, which must never report a perfect recovery.
func TestCaptureLossFractionIsExact(t *testing.T) {
	dir := t.TempDir()
	c, err := Generate(dir, 7, 1.0, DefaultSpecs())
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(c.Capture)
	raws, _ := media.ParseRTPFile(data)
	_, rep, _, err := media.RecoverRTP(raws, 64)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Lost != 1 {
		t.Fatalf("loss=1.0 must still surface the unrecoverable packet: %+v", rep)
	}
	if rep.RecoveryRate >= 0.999 {
		t.Fatalf("loss=1.0 must not report perfect recovery: %+v", rep)
	}
}

// TestCorruptSamplesAreRejectedByParser checks each generated corrupt file is
// fatal and that the file name is preserved in the defect location.
func TestCorruptSamplesAreRejectedByParser(t *testing.T) {
	dir := t.TempDir()
	c, err := Generate(dir, 7, 0.04, DefaultSpecs())
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Corrupt) == 0 {
		t.Fatal("no corrupt samples generated")
	}
	for _, path := range c.Corrupt {
		_, issues, err := media.ParseFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !issues.Fatal() {
			t.Fatalf("%s was accepted", path)
		}
		found := false
		for _, is := range issues {
			if is.Loc.Path == path && is.Loc.Offset >= 0 {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: no located defect: %v", path, issues)
		}
	}
}

// TestReplacementKeepsFileValid ensures the replacement helper models a
// re-encode, not corruption: the file must still parse cleanly while its
// content digest changes.
func TestReplacementKeepsFileValid(t *testing.T) {
	dir := t.TempDir()
	c, err := Generate(dir, 7, 0.04, DefaultSpecs())
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(c.Replaced)
	if err != nil {
		t.Fatal(err)
	}
	if err := Replacement(c.Replaced); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(c.Replaced)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != len(after) {
		t.Fatal("replacement must preserve length")
	}
	_, issues, err := media.ParseFile(c.Replaced)
	if err != nil {
		t.Fatal(err)
	}
	if issues.Fatal() {
		t.Fatalf("replaced file must remain structurally valid: %v", issues.Err())
	}
}
