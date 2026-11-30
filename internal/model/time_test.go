package model

import (
	"errors"
	"testing"
)

func tb(n, d int64) Timebase { return Timebase{Num: n, Den: d} }

func TestValidate(t *testing.T) {
	if err := tb(1, 90000).Validate(); err != nil {
		t.Fatalf("valid base rejected: %v", err)
	}
	for _, b := range []Timebase{tb(0, 1), tb(1, 0), tb(-1, 100)} {
		if err := b.Validate(); err == nil {
			t.Fatalf("invalid base %v accepted", b)
		}
	}
}

func TestConvertExact(t *testing.T) {
	i := Instant{Ticks: 90000, Base: tb(1, 90000)}
	got, err := i.Convert(tb(1, 1000))
	if err != nil {
		t.Fatal(err)
	}
	if got.Ticks != 1000 {
		t.Fatalf("got %d ticks, want 1000", got.Ticks)
	}
}

func TestConvertInexact(t *testing.T) {
	i := Instant{Ticks: 1, Base: tb(1, 90000)}
	if _, err := i.Convert(tb(1, 1000)); err == nil {
		t.Fatal("expected inexact conversion error")
	}
}

func TestConvertOverflow(t *testing.T) {
	i := Instant{Ticks: 1<<62 - 1, Base: tb(1, 1)}
	if _, err := i.Convert(tb(1, 1<<40)); err == nil {
		t.Fatal("expected overflow error")
	}
}

func TestCompareCrossBase(t *testing.T) {
	a := Instant{Ticks: 90000, Base: tb(1, 90000)}
	b := Instant{Ticks: 1000, Base: tb(1, 1000)}
	c, err := Compare(a, b)
	if err != nil || c != 0 {
		t.Fatalf("compare=%d err=%v, want 0", c, err)
	}
	d, _ := Compare(a, Instant{Ticks: 1001, Base: tb(1, 1000)})
	if d != -1 {
		t.Fatalf("compare=%d, want -1", d)
	}
}

func TestAddSub(t *testing.T) {
	a := Instant{Ticks: 100, Base: tb(1, 90000)}
	b := Instant{Ticks: 50, Base: tb(1, 90000)}
	s, err := Add(a, b)
	if err != nil || s.Ticks != 150 {
		t.Fatalf("add=%v err=%v", s, err)
	}
	d, err := Sub(a, b)
	if err != nil || d.Ticks != 50 {
		t.Fatalf("sub=%v err=%v", d, err)
	}
	if _, err := Add(a, Instant{Ticks: 1, Base: tb(1, 1000)}); err == nil {
		t.Fatal("expected timebase mismatch error")
	}
	if _, err := Add(Instant{Ticks: 1 << 62, Base: tb(1, 1)}, Instant{Ticks: 1 << 62, Base: tb(1, 1)}); err == nil {
		t.Fatal("expected overflow error")
	}
}

func TestErrorFields(t *testing.T) {
	e := &Error{Stage: StageParse, File: "a.ts", Track: "v1", Offset: 376, Reason: "truncated", Err: errors.New("short packet")}
	s := e.Error()
	for _, want := range []string{"parse", "a.ts", "v1", "376", "truncated", "short packet"} {
		if !contains(s, want) {
			t.Fatalf("error string %q missing %q", s, want)
		}
	}
	if !errors.Is(e, e.Err) && e.Unwrap() == nil {
		t.Fatal("unwrap broken")
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
