package fault

import (
	"errors"
	"fmt"
	"testing"
)

func TestErrorFormatAndLocation(t *testing.T) {
	e := New(CodeTruncatedBox, "box payload cut short").At(Location{
		Component: "scan", Box: "moov", Offset: 2048,
	})
	if e.Error() != "TRUNCATED_BOX @scan [box=moov] [offset=2048]: box payload cut short" {
		t.Fatalf("unexpected message: %q", e.Error())
	}
	if !Is(e, CodeTruncatedBox) {
		t.Fatal("code mismatch")
	}
}

func TestAsWrapsUnknownErrors(t *testing.T) {
	raw := errors.New("disk on fire")
	e := As(raw)
	if e.Code != CodeIO || e.Msg != "disk on fire" {
		t.Fatalf("wrap = %+v", e)
	}
	if As(nil) != nil {
		t.Fatal("nil should map to nil")
	}
	wrapped := fmt.Errorf("outer: %w", New(CodeBadLength, "len"))
	if !Is(wrapped, CodeBadLength) {
		t.Fatal("wrapped fault not recognized")
	}
}

func TestExitCodes(t *testing.T) {
	cases := map[Code]int{
		CodeTruncatedBox: 2,
		CodeBadLength:    2,
		CodeMissingIndex: 2,
		CodeConstraint:   3,
		CodeBlocked:      3,
		CodeChecksum:     4,
		CodeUndeliverable: 4,
		CodeTaskFailed:   1,
		CodeNone:         0,
	}
	for code, want := range cases {
		var err error
		if code != CodeNone {
			err = New(code, "x")
		}
		if got := ExitCode(err); got != want {
			t.Errorf("ExitCode(%s) = %d, want %d", code, got, want)
		}
	}
}
