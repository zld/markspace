package fault

import (
	"errors"
	"strings"
	"testing"
)

func TestErrorCarriesStageReasonOffset(t *testing.T) {
	err := New(StageParse, ReasonTruncatedBox, 42, "box %q ends past EOF", "moof")
	msg := err.Error()
	for _, want := range []string{"parse", "truncated_box", "byte 42", "moof"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("message %q missing %q", msg, want)
		}
	}
	if off, ok := OffsetOf(err); !ok || off != 42 {
		t.Fatalf("OffsetOf = %d, %v", off, ok)
	}
	if r, ok := ReasonOf(err); !ok || r != ReasonTruncatedBox {
		t.Fatalf("ReasonOf = %q, %v", r, ok)
	}
}

func TestWrapKeepsCause(t *testing.T) {
	cause := errors.New("underlying")
	err := Wrap(StageNormalize, ReasonInvalidTimescale, 7, cause)
	if !errors.Is(err, cause) {
		t.Fatal("wrapped cause not reachable")
	}
	if off, _ := OffsetOf(err); off != 7 {
		t.Fatalf("offset = %d", off)
	}
	if _, ok := ReasonOf(cause); ok {
		t.Fatal("plain error unexpectedly has a reason")
	}
}
