package fault

import (
	"errors"
	"testing"
)

func TestErrorCarriesLocation(t *testing.T) {
	e := New(CodeDigest, "verify", "video.mp4", 4096, "frame %d digest mismatch", 3)
	if e.Code != CodeDigest || e.Stage != "verify" || e.Offset != 4096 {
		t.Fatalf("unexpected error: %+v", e)
	}
	if e.ExitCode() != 2 {
		t.Fatalf("integrity failure must exit 2, got %d", e.ExitCode())
	}
	r := e.WithRange(4096, 4600).WithTrack(7)
	if r.End != 4600 || r.Track != 7 || e.End != -1 {
		t.Fatalf("range/track copy wrong: %+v vs %+v", r, e)
	}
}

func TestInternalExitCode(t *testing.T) {
	e := AsError("parse", errors.New("boom"))
	if e.Code != CodeInternal || e.ExitCode() != 1 || e.Offset != -1 {
		t.Fatalf("unexpected wrap: %+v", e)
	}
	if AsError("parse", nil) != nil {
		t.Fatal("nil error must stay nil")
	}
}
