package video

import (
	"strings"
	"testing"

	"avcheck/internal/fault"
)

func nclx(primaries, transfer, matrix uint16, full bool) []byte {
	b := make([]byte, 11)
	copy(b, "nclx")
	b[4] = byte(primaries >> 8)
	b[5] = byte(primaries)
	b[6] = byte(transfer >> 8)
	b[7] = byte(transfer)
	b[8] = byte(matrix >> 8)
	b[9] = byte(matrix)
	if full {
		b[10] = 0x80
	}
	return b
}

func TestParseColr(t *testing.T) {
	c, err := ParseColr(nclx(1, 1, 1, true), 64)
	if err != nil {
		t.Fatal(err)
	}
	if c.Primaries != 1 || c.Transfer != 1 || c.Matrix != 1 || !c.FullRange || c.Offset != 64 {
		t.Fatalf("decoded %+v", c)
	}
}

func TestParseColrRejectsBadInput(t *testing.T) {
	if _, err := ParseColr([]byte("ncl"), 10); err == nil {
		t.Fatal("short box accepted")
	} else if r, _ := fault.ReasonOf(err); r != fault.ReasonInvalidColor {
		t.Fatalf("reason = %q", r)
	}
	if _, err := ParseColr(append([]byte("rICC"), make([]byte, 16)...), 10); err == nil {
		t.Fatal("non-nclx type accepted")
	}
	if _, err := ParseColr(nclx(0, 1, 1, false), 10); err == nil {
		t.Fatal("zero primaries accepted")
	}
}

func TestResolveFirstValidWinsAndConflictsKept(t *testing.T) {
	a, _ := ParseColr(nclx(1, 1, 1, true), 100)
	b, _ := ParseColr(nclx(9, 16, 9, true), 200)
	c, _ := ParseColr(nclx(1, 1, 1, true), 300)
	res, err := Resolve([]Color{a, b, c})
	if err != nil {
		t.Fatal(err)
	}
	if !sameColor(res.Baseline, a) || res.Baseline.Offset != 100 {
		t.Fatalf("baseline %+v", res.Baseline)
	}
	if len(res.Conflicts) != 1 {
		t.Fatalf("conflicts = %d", len(res.Conflicts))
	}
	got := res.Conflicts[0]
	if got.Conflicting.Primaries != 9 || got.Conflicting.Offset != 200 {
		t.Fatalf("conflict %+v", got)
	}
	if len(res.Sources) != 3 {
		t.Fatalf("sources = %d", len(res.Sources))
	}
}

func TestResolveEmptyIsFault(t *testing.T) {
	_, err := Resolve(nil)
	if err == nil || !strings.Contains(err.Error(), "no valid color") {
		t.Fatalf("err = %v", err)
	}
}
