package main

import "testing"

func TestParseRange(t *testing.T) {
	win, err := parseRange("2/1:5/1")
	if err != nil {
		t.Fatal(err)
	}
	if win.StartNum != 2 || win.StartDen != 1 || win.EndNum != 5 || win.EndDen != 1 {
		t.Fatalf("window = %+v", win)
	}
	// Fractional boundaries.
	win, err = parseRange("1/2:3/4")
	if err != nil || win.StartNum != 1 || win.EndDen != 4 {
		t.Fatalf("fractional window = %+v, %v", win, err)
	}
}

func TestParseRangeRejects(t *testing.T) {
	for _, s := range []string{"bad", "1/1", "1:2/1", "/1:2/1", "1/0:2/1", "a/b:c/d"} {
		if _, err := parseRange(s); err == nil {
			t.Fatalf("range %q should be rejected", s)
		}
	}
}

func TestParseFraction(t *testing.T) {
	n, d, err := parseFraction("123/45")
	if err != nil || n != 123 || d != 45 {
		t.Fatalf("fraction = %d/%d, %v", n, d, err)
	}
	if _, _, err := parseFraction("12/0"); err == nil {
		t.Fatal("zero denominator must fail")
	}
	if _, _, err := parseFraction("-1/2"); err == nil {
		t.Fatal("negative numerator must fail")
	}
}

func TestParseInt64(t *testing.T) {
	v, err := parseInt64("42")
	if err != nil || v != 42 {
		t.Fatalf("parseInt64 = %d, %v", v, err)
	}
	if _, err := parseInt64(""); err == nil {
		t.Fatal("empty string must fail")
	}
	if _, err := parseInt64("12a"); err == nil {
		t.Fatal("trailing non-digit must fail")
	}
}

func TestSwapAdjacent(t *testing.T) {
	got := swapAdjacent(5)
	want := []int{1, 0, 3, 2, 4}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("permutation = %v, want %v", got, want)
		}
	}
}

func TestResolveResumeInputFallback(t *testing.T) {
	// Explicit input always wins when present.
	if _, err := resolveResumeInput("nonexistent", "."); err == nil {
		t.Fatal("explicit missing input should error")
	}
	// Empty candidates (no input, dirs without good.mp4) return an error.
	if _, err := resolveResumeInput("", t.TempDir()); err == nil {
		t.Fatal("missing good.mp4 should error")
	}
}

func TestParseVerifyFlags(t *testing.T) {
	f, err := parseVerify([]string{"--input", "a.mp4", "--range", "0/1:1/1"})
	if err != nil || f.input != "a.mp4" || f.range_ != "0/1:1/1" {
		t.Fatalf("flags = %+v, %v", f, err)
	}
	if _, err := parseVerify([]string{"--trace", "x"}); err == nil {
		t.Fatal("missing --input must fail")
	}
	if _, err := parseVerify([]string{"--input"}); err == nil {
		t.Fatal("dangling flag must fail")
	}
	if _, err := parseVerify([]string{"--input", "a", "--bogus"}); err == nil {
		t.Fatal("unknown flag must fail")
	}
}
