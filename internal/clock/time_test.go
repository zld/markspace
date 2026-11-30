package clock

import (
	"errors"
	"testing"
)

func TestFromTicksExact(t *testing.T) {
	cases := []struct {
		n, rate, want int64
	}{
		{90000, 90000, 1_000_000_000},
		{45000, 90000, 500_000_000},
		{1, 90_000_000, 11}, // 11.1 ns rounds to 11
		{0, 1000, 0},
	}
	for _, c := range cases {
		got, err := FromTicks(c.n, c.rate)
		if err != nil {
			t.Fatalf("FromTicks(%d,%d): %v", c.n, c.rate, err)
		}
		if got != c.want {
			t.Fatalf("FromTicks(%d,%d) = %d, want %d", c.n, c.rate, got, c.want)
		}
	}
	if _, err := FromTicks(1, 0); !errors.Is(err, ErrBadTimescale) {
		t.Fatal("zero timescale accepted")
	}
}

func TestRescaleIsInteger(t *testing.T) {
	// 1/3 second at 90 kHz -> nanoseconds.
	got, err := Rescale(30000, 90000, 1_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if got != 333_333_333 {
		t.Fatalf("got %d", got)
	}
}

func TestUnwrapMonotonicAcrossWrap(t *testing.T) {
	u := NewUnwrapper(PCRModulus, MHz90k)
	seq := []uint64{PCRModulus - 5, PCRModulus - 1, 3, 10}
	var prev uint64
	for i, raw := range seq {
		got, kind, err := u.Unwrap(raw)
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if i > 0 && got <= prev {
			t.Fatalf("step %d not monotonic: %d after %d", i, got, prev)
		}
		if i == 2 && kind != "wrap" {
			t.Fatalf("step %d kind = %q, want wrap", i, kind)
		}
		prev = got
	}
	if u.acc != PCRModulus+10 {
		t.Fatalf("unwrapped = %d, want %d", u.acc, uint64(PCRModulus+10))
	}
}

func TestUnwrapRegressionIsError(t *testing.T) {
	u := NewUnwrapper(PCRModulus, MHz90k)
	if _, _, err := u.Unwrap(1_000_000); err != nil {
		t.Fatal(err)
	}
	_, _, err := u.Unwrap(500_000)
	if !errors.Is(err, ErrPCRRegression) {
		t.Fatalf("err = %v, want regression", err)
	}
	// State must be untouched so the next valid sample still works.
	got, _, err := u.Unwrap(1_090_000)
	if err != nil {
		t.Fatal(err)
	}
	if got != 1_090_000 {
		t.Fatalf("got %d", got)
	}
}

func TestUnwrapOutOfRange(t *testing.T) {
	u := NewUnwrapper(PCRModulus, MHz90k)
	if _, _, err := u.Unwrap(PCRModulus); !errors.Is(err, ErrPCRStepTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

func TestFramePeriod(t *testing.T) {
	got, err := FramePeriod(30000, 1001)
	if err != nil {
		t.Fatal(err)
	}
	// 29.97 fps -> 33_366_667 ns.
	if got != 33_366_667 {
		t.Fatalf("got %d", got)
	}
}
