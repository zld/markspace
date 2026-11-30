package fault

import (
	"errors"
	"testing"
)

func TestErrorPreservesOriginalOffset(t *testing.T) {
	e := New(KindTruncated, "seg1.m4s", 42, "probe", errors.New("box header cut"))
	if e.Offset != 42 || e.File != "seg1.m4s" {
		t.Fatalf("offset/file lost: %+v", e)
	}
	if msg := e.Error(); msg == "" || !contains(msg, "@offset 42") {
		t.Fatalf("error string must show original offset, got %q", msg)
	}
	var fe *Error
	if !errors.As(error(e), &fe) || fe.Kind != KindTruncated {
		t.Fatal("errors.As must recover the fault")
	}
}

func TestAtLineAndFirstOffset(t *testing.T) {
	e1 := AtLine(New(KindManifest, "p.m3u8", -1, "parse", errors.New("x")), 7)
	e2 := New(KindTruncated, "a.m4s", 9, "probe", errors.New("y"))
	e3 := New(KindInvalidBox, "b.m4s", 3, "probe", errors.New("z"))
	if e1.Line != 7 || e1.Offset != -1 {
		t.Fatalf("line not attached: %+v", e1)
	}
	if got := FirstOffset([]error{e1, e2, e3}); got != 3 {
		t.Fatalf("first offset = %d, want 3", got)
	}
	if got := FirstOffset([]error{e1}); got != -1 {
		t.Fatalf("non-addressable errors must yield -1, got %d", got)
	}
	if !Has([]error{e1, e2}, KindTruncated) || Has([]error{e1}, KindTimeOverflow) {
		t.Fatal("Kind classification wrong")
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
