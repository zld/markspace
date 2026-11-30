package errors

import (
	"errors"
	"testing"
)

func TestStructuredFields(t *testing.T) {
	e := New(StageMP4, ReasonInvalidSample, "trace.mp4", 4096, "negative duration")
	if e.Source != "trace.mp4" || e.Offset != 4096 || e.Stage != StageMP4 || e.Reason != ReasonInvalidSample {
		t.Fatalf("fields lost: %+v", e)
	}
	if e.Error() == "" {
		t.Fatal("empty error string")
	}
}

func TestWrapUnwrap(t *testing.T) {
	base := errors.New("disk full")
	e := Wrap(StageIndex, ReasonIO, "index.bin", 128, "write failed", base)
	if !errors.Is(e, base) {
		t.Fatal("Unwrap chain broken")
	}
}

func TestCodeOf(t *testing.T) {
	cases := []struct {
		reason Reason
		want   ExitCode
	}{
		{ReasonMalformedLine, ExitCorruptInput},
		{ReasonInvalidSample, ExitCorruptInput},
		{ReasonIO, ExitLocalFailure},
		{ReasonCheckpoint, ExitLocalFailure},
		{ReasonBadChecksum, ExitLocalFailure},
		{ReasonInterrupted, ExitInterrupted},
	}
	for _, c := range cases {
		if got := CodeOf(New(StageIngest, c.reason, "x", -1, "")); got != c.want {
			t.Fatalf("%s -> %d, want %d", c.reason, got, c.want)
		}
	}
	if CodeOf(nil) != ExitOK {
		t.Fatal("nil error must map to exit 0")
	}
}
