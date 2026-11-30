package clock

import "testing"

func TestRationalConvert(t *testing.T) {
	cases := []struct {
		name string
		r    Rational
		in   int64
		want MediaTick
	}{
		{"90k identity", Rational{MediaRate, 90000}, 90000, MediaTick(MediaRate)},
		{"8k up", Rational{MediaRate, 8000}, 8000, MediaTick(MediaRate)},
		{"48k up", Rational{MediaRate, 48000}, 48000, MediaTick(MediaRate)},
		{"44100 truncates", Rational{MediaRate, 44100}, 44100, MediaTick(MediaRate)},
		{"zero", Rational{MediaRate, 90000}, 0, 0},
		{"negative", Rational{MediaRate, 8000}, -8000, -MediaTick(MediaRate)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.r.Convert(tc.in)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("Convert(%d) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

func TestRationalInvalid(t *testing.T) {
	for _, r := range []Rational{{0, 90000}, {90000, 0}, {-1, 1}, {1, -1}} {
		if r.Valid() {
			t.Fatalf("Rational%+v should be invalid", r)
		}
		if _, err := r.Convert(1); err != ErrInvalidScale {
			t.Fatalf("Convert on %+v: want ErrInvalidScale, got %v", r, err)
		}
	}
}

func TestConvertOverflow(t *testing.T) {
	r := Rational{MediaRate, 8000}
	if _, err := r.Convert(1 << 62); err != ErrOverflow {
		t.Fatalf("want ErrOverflow, got %v", err)
	}
	if _, err := r.Convert(-(1 << 62)); err != ErrOverflow {
		t.Fatalf("want ErrOverflow, got %v", err)
	}
	big := Rational{1 << 40, 1}
	if _, err := big.Convert(1 << 30); err != ErrOverflow {
		t.Fatalf("want ErrOverflow for out-of-range result, got %v", err)
	}
}

func TestAddAndAbsDelta(t *testing.T) {
	got, err := Add(MaxTick-1, 1)
	if err != nil || got != MaxTick {
		t.Fatalf("Add near max failed: got %d err %v", got, err)
	}
	if _, err := Add(MaxTick, 1); err != ErrOverflow {
		t.Fatalf("Add past max: want ErrOverflow, got %v", err)
	}
	if _, err := Add(-MaxTick, -1); err != ErrOverflow {
		t.Fatalf("Add past min: want ErrOverflow, got %v", err)
	}
	if AbsDelta(3, 10) != 7 || AbsDelta(10, 3) != 7 {
		t.Fatal("AbsDelta wrong")
	}
}
