package mux

import (
	"path/filepath"
	"testing"

	"mediacross/internal/clock"
	"mediacross/internal/report"
)

func TestVerifyProvesPayloadsByteIdentical(t *testing.T) {
	_, tracks := buildSource(t)
	dest := filepath.Join(t.TempDir(), "v.mp4")
	res, err := Write(dest, tracks, Options{})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := Verify(dest, res, clock.Rational{})
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if len(rep.Checks) != 12 {
		t.Fatalf("checks = %d, want 12", len(rep.Checks))
	}
	if rep.ByteDelta != 0 {
		t.Fatalf("byte delta = %d, want 0", rep.ByteDelta)
	}
	if rep.DurationErr.Cmp(clock.OneMicrosecond()) > 0 {
		t.Fatalf("duration error = %s", String(rep.DurationErr))
	}
	for _, c := range rep.Checks {
		if c.ByteDelta != 0 {
			t.Fatalf("per-sample byte delta = %d", c.ByteDelta)
		}
		if c.DurationError.Cmp(clock.OneMicrosecond()) > 0 {
			t.Fatalf("per-sample duration error = %s", String(c.DurationError))
		}
	}
}

func TestVerifyRejectsTamperedOutput(t *testing.T) {
	_, tracks := buildSource(t)
	dest := filepath.Join(t.TempDir(), "v.mp4")
	res, err := Write(dest, tracks, Options{})
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt the first payload byte in the file without touching provenance.
	data, err := readFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	data[res.Samples[0].OutputOffset] ^= 0xFF
	if err := writeFile(dest, data); err != nil {
		t.Fatal(err)
	}
	_, err = Verify(dest, res, clock.Rational{})
	if f := report.AsFault(err); f == nil || (f.Class != report.ClassOutputMismatch && f.Class != report.ClassVerifyFailed) {
		t.Fatalf("tamper err = %v", err)
	}
}
