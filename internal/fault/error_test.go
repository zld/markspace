package fault

import (
	"errors"
	"fmt"
	"testing"
)

func TestErrorAnnotations(t *testing.T) {
	base := New(CodeCorruptBox, "bad box").AtOffset(42).AtTrack(3).AtNode("scan")
	if base.Offset != 42 || base.TrackID != 3 || base.Node != "scan" || base.Code != CodeCorruptBox {
		t.Fatalf("annotation lost: %+v", base)
	}
	if s := base.Error(); s == "" || !contains(s, "offset=42") || !contains(s, "track=3") {
		t.Fatalf("Error() missing detail: %s", s)
	}
	// Annotations must not mutate the original value.
	derived := base.AtOffset(7)
	if base.Offset != 42 || derived.Offset != 7 {
		t.Fatal("annotator must return a copy")
	}
}

func TestAsErrorWrapsUnknown(t *testing.T) {
	fe := AsError(fmt.Errorf("plain"))
	if fe.Code != CodeUnknown {
		t.Fatalf("got code %s", fe.Code)
	}
	if AsError(nil) != nil {
		t.Fatal("nil should map to nil")
	}
}

func TestUnwrap(t *testing.T) {
	cause := errors.New("root")
	e := New(CodeNodeFailed, "boom").Wrap(cause)
	if !errors.Is(e, cause) {
		t.Fatal("Unwrap chain broken")
	}
}

func TestAnnotateHelpers(t *testing.T) {
	if AtOffset(nil, 1) != nil || AtTrack(nil, 1) != nil || AtNode(nil, "x") != nil {
		t.Fatal("nil annotation must stay nil")
	}
	e := AtOffset(fmt.Errorf("p"), 9)
	if AsError(e).Offset != 9 {
		t.Fatal("AtOffset did not preserve offset on unknown error")
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
