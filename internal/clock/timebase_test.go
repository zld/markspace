package clock

import (
	"math"
	"math/big"
	"testing"

	"mediasync/internal/mserr"
)

func TestConvertExact(t *testing.T) {
	cases := []struct {
		ms   int64
		want int64
	}{
		{0, 0},
		{1, 90},
		{1000, 90000},
		{1500, 135000},
		{12345, 1111050},
	}
	for _, c := range cases {
		got, err := Canonical.Convert(c.ms, 1000)
		if err != nil {
			t.Fatalf("Convert(%d): %v", c.ms, err)
		}
		if got != c.want {
			t.Fatalf("Convert(%d) = %d, want %d", c.ms, got, c.want)
		}
	}
}

func TestConvertRoundingWithinOneTick(t *testing.T) {
	// 1/7 second in ticks is 90000/7 = 12857.14..., nearest is 12857.
	got, err := Canonical.Convert(1, 7)
	if err != nil {
		t.Fatal(err)
	}
	if got != 12857 {
		t.Fatalf("got %d want 12857", got)
	}
	// Half-tick case: 90000/2 = 45000 exact; 90000/3=30000 exact.
	for num := int64(0); num < 200; num++ {
		for den := int64(1); den < 100; den++ {
			got, err := Canonical.Convert(num, den)
			if err != nil {
				t.Fatalf("Convert(%d/%d): %v", num, den, err)
			}
			exact := new(big.Rat).SetFrac64(num*Canonical.TicksPerSecond, den)
			diff := new(big.Rat).Sub(exact, new(big.Rat).SetInt64(got))
			diff.Abs(diff)
			if diff.Cmp(big.NewRat(1, 2)) > 0 {
				t.Fatalf("Convert(%d/%d)=%d exceeds half tick: %s", num, den, got, diff.RatString())
			}
		}
	}
}

func TestFrameTickRates(t *testing.T) {
	cases := []struct {
		frame int64
		rate  Rate
		want  int64
	}{
		{24, Rate24, 90000},         // one second at 24fps
		{25, Rate25, 90000},         // one second at 25fps
		{50, Rate50, 90000},         // one second at 50fps
		{30, Rate30, 90000},         // one second at 30fps
		{30000, Rate2997, 90090000}, // 1001 seconds at 29.97
	}
	for _, c := range cases {
		got, err := Canonical.FrameTick(c.frame, c.rate)
		if err != nil {
			t.Fatalf("FrameTick(%d,%s): %v", c.frame, c.rate, err)
		}
		if got != c.want {
			t.Fatalf("FrameTick(%d,%s)=%d want %d", c.frame, c.rate, got, c.want)
		}
	}
}

func TestFrameTickRejectsNegative(t *testing.T) {
	_, err := Canonical.FrameTick(-1, Rate24)
	if !mserr.HasCode(err, mserr.InvalidTime) {
		t.Fatalf("expected InvalidTime, got %v", err)
	}
}

func TestConvertRejectsNegative(t *testing.T) {
	if _, err := Canonical.Convert(-1, 1000); !mserr.HasCode(err, mserr.InvalidTime) {
		t.Fatalf("expected InvalidTime, got %v", err)
	}
	if _, err := Canonical.Convert(1, 0); !mserr.HasCode(err, mserr.InvalidRange) {
		t.Fatalf("expected InvalidRange, got %v", err)
	}
}

func TestDriftFitIdentity(t *testing.T) {
	m := NewDrift(Canonical)
	samples := []DriftSample{{0, 0}, {90000, 90000}, {180000, 180000}}
	if err := m.Fit(samples); err != nil {
		t.Fatal(err)
	}
	if m.Scale() != "1" {
		t.Fatalf("scale = %s", m.Scale())
	}
	got, err := m.Correct(45000)
	if err != nil {
		t.Fatal(err)
	}
	if got != 45000 {
		t.Fatalf("Correct(45000)=%d", got)
	}
}

func TestDriftFitAffine(t *testing.T) {
	// Reference clock runs 1% fast and offset by 90 ticks.
	m := NewDrift(Canonical)
	samples := make([]DriftSample, 0, 10)
	for i := int64(0); i < 10; i++ {
		src := i * 90000
		ref := src + src/100 + 90
		samples = append(samples, DriftSample{Source: src, Ref: ref})
	}
	if err := m.Fit(samples); err != nil {
		t.Fatal(err)
	}
	got, err := m.Correct(5 * 90000)
	if err != nil {
		t.Fatal(err)
	}
	want := int64(5*90000 + (5*90000)/100 + 90)
	if got != want {
		t.Fatalf("Correct=%d want %d", got, want)
	}
	corr, ok := m.LastCorrection()
	if !ok || corr != want-5*90000 {
		t.Fatalf("LastCorrection=%d,%v", corr, ok)
	}
}

func TestDriftFitRejectsDegenerate(t *testing.T) {
	m := NewDrift(Canonical)
	if err := m.Fit(nil); !mserr.HasCode(err, mserr.InvalidRange) {
		t.Fatalf("expected InvalidRange, got %v", err)
	}
	if err := m.Fit([]DriftSample{{5, 5}, {5, 6}}); !mserr.HasCode(err, mserr.InvalidRange) {
		t.Fatalf("expected InvalidRange for shared source, got %v", err)
	}
}

func TestDriftApplySum(t *testing.T) {
	m := NewDrift(Canonical)
	if err := m.Fit([]DriftSample{{0, 2}, {1000, 1005}}); err != nil {
		t.Fatal(err)
	}
	out, total, err := m.Apply([]int64{0, 1000})
	if err != nil {
		t.Fatal(err)
	}
	_ = out
	if total == 0 {
		t.Fatalf("expected non-zero total correction")
	}
}

func TestConvertRejectsOverflow(t *testing.T) {
	if _, err := Canonical.Convert(math.MaxInt64, 1); !mserr.HasCode(err, mserr.OutOfBounds) {
		t.Fatalf("expected OutOfBounds, got %v", err)
	}
	if _, err := Canonical.FrameTick(math.MaxInt64, Rate24); !mserr.HasCode(err, mserr.OutOfBounds) {
		t.Fatalf("expected OutOfBounds, got %v", err)
	}
}
