package fixture

import (
	"os"
	"path/filepath"
	"testing"

	"mediavault/internal/rtpevent"
	"mediavault/internal/wav"
)

func TestGenerateProducesReadableMaterial(t *testing.T) {
	dir := t.TempDir()
	spec := DefaultSpec(7)
	wavPath, rtpPath, err := Generate(dir, spec)
	if err != nil {
		t.Fatal(err)
	}
	fr, err := wav.Open(wavPath)
	if err != nil {
		t.Fatalf("generated WAV must validate: %v", err)
	}
	defer fr.Close()
	if fr.Format.SampleRate != 48000 || fr.Format.Channels != 2 || fr.Format.BitsPerSample != 16 {
		t.Fatalf("unexpected format: %+v", fr.Format)
	}
	if fr.Format.Frames != int64(spec.Frames) {
		t.Fatalf("frames %d, want %d", fr.Format.Frames, spec.Frames)
	}

	events, err := rtpevent.ReadFile(rtpPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != spec.EventCount {
		t.Fatalf("events %d, want %d", len(events), spec.EventCount)
	}
	// Anchor event has zero relative time; every event must be exact.
	if events[0].Time.Num != 0 {
		t.Fatalf("anchor time must be zero, got %v", events[0].Time)
	}
	for i, ev := range events {
		if ev.ID != eventID(i) || ev.ClockRate != spec.RTPClock {
			t.Fatalf("event %d fields wrong: %+v", i, ev)
		}
	}

	// Determinism: regenerating with the same seed yields identical bytes.
	wav2, rtp2, err := Generate(t.TempDir(), spec)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := os.ReadFile(wavPath)
	b, _ := os.ReadFile(wav2)
	if string(a) != string(b) {
		t.Fatal("WAV generation must be deterministic for a seed")
	}
	ra, _ := os.ReadFile(rtpPath)
	rb, _ := os.ReadFile(rtp2)
	if string(ra) != string(rb) {
		t.Fatal("event generation must be deterministic for a seed")
	}
}

func TestCorruptionKinds(t *testing.T) {
	dir := t.TempDir()
	spec := DefaultSpec(7)
	wavPath, _, err := Generate(dir, spec)
	if err != nil {
		t.Fatal(err)
	}
	off, err := Corrupt(wavPath, CorruptPartialFrame)
	if err != nil {
		t.Fatal(err)
	}
	if off <= 0 {
		t.Fatal("corruption must report a positive offset")
	}
	fr, err := wav.Open(wavPath)
	if fr == nil {
		t.Fatal("partial-frame corruption must keep the reader usable")
	}
	defer fr.Close()
	we, ok := err.(*wav.Error)
	if !ok || we.Code != wav.ErrPartialFrame {
		t.Fatalf("want %s, got %v", wav.ErrPartialFrame, err)
	}

	// Header-level corruption rejects the file structurally.
	dir2 := t.TempDir()
	p2, _, _ := Generate(dir2, spec)
	if _, err := Corrupt(p2, CorruptTruncHeader); err != nil {
		t.Fatal(err)
	}
	if _, err := wav.Open(p2); err == nil {
		t.Fatal("truncated header must be rejected")
	}

	// Unknown corruption kind is an error and leaves the file untouched.
	dir3 := t.TempDir()
	p3, _, _ := Generate(dir3, spec)
	before, _ := os.ReadFile(p3)
	if _, err := Corrupt(p3, "nonsense"); err == nil {
		t.Fatal("unknown corruption kind must fail")
	}
	after, _ := os.ReadFile(p3)
	if filepath.Base(p3) == "" || string(before) != string(after) {
		t.Fatal("failed corruption must not modify the file")
	}
}
