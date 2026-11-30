package mserr

import (
	"errors"
	"fmt"
	"testing"
)

func TestErrorRendering(t *testing.T) {
	err := New(Overlap, "subtitle.parse", "cue overlaps previous").
		WithTrack("subs:en").
		WithLine(17).
		WithTick(90000)
	got := err.Error()
	want := "mserr[overlap] subtitle.parse track=subs:en line=17 tick=90000: cue overlaps previous"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestErrorImmutability(t *testing.T) {
	base := New(InvalidTime, "x", "msg")
	a := base.WithLine(3)
	b := base.WithLine(4)
	if a.Line == b.Line {
		t.Fatalf("location helpers mutated shared error")
	}
	if base.HasLine {
		t.Fatalf("base mutated")
	}
}

func TestErrorIsByCode(t *testing.T) {
	err := New(TruncatedInput, "mp4.scan", "short")
	if !errors.Is(err, New(TruncatedInput, "other", "different message")) {
		t.Fatalf("errors.Is should match by code")
	}
	if errors.Is(err, New(InvalidBox, "other", "x")) {
		t.Fatalf("errors.Is should not match different codes")
	}
}

func TestListAggregation(t *testing.T) {
	var l List
	l.Add(New(Overlap, "a", "one").WithLine(2))
	l.Add(nil)
	l.Add(fmt.Errorf("plain"))
	var inner List
	inner.Add(New(InvalidTime, "b", "two").WithLine(1))
	l.Add(&inner)
	if l.Len() != 3 {
		t.Fatalf("Len=%d want 3", l.Len())
	}
	if l.Err() == nil {
		t.Fatalf("Err should be non-nil")
	}
	sorted := l.Sorted()
	if !sorted[0].HasLine || sorted[0].Line != 1 {
		t.Fatalf("sorted first item should be line 1: %v", sorted[0])
	}
	codes := l.Codes()
	if len(codes) != 3 {
		t.Fatalf("codes=%v", codes)
	}
	if !HasCode(&l, Overlap) {
		t.Fatalf("HasCode should find Overlap in list")
	}
	if HasCode(&l, NoCommonKeyframe) {
		t.Fatalf("HasCode should not find absent code")
	}
	var empty List
	if empty.Err() != nil {
		t.Fatalf("empty list must yield nil")
	}
}

func TestListUnwrap(t *testing.T) {
	var l List
	inner := New(InvalidRange, "x", "y")
	l.Add(inner)
	var target *Error
	if !errors.As(&l, &target) {
		t.Fatalf("errors.As should reach the inner Error")
	}
	if target.Code != InvalidRange {
		t.Fatalf("target.Code=%s", target.Code)
	}
}
