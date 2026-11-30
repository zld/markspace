package archive

import (
	"errors"
	"math"
	"testing"
)

func TestTicksToNanos(t *testing.T) {
	cases := []struct {
		name    string
		ticks   int64
		scale   uint64
		want    int64
		wantErr error
	}{
		{"zero", 0, DefaultTimecodeScaleNs, 0, nil},
		{"milliseconds", 2500, DefaultTimecodeScaleNs, 2_500_000_000, nil},
		{"microsecond scale", 3, 1000, 3000, nil},
		{"negative ticks", -1, DefaultTimecodeScaleNs, 0, ErrClockNegative},
		{"zero scale", 1, 0, 0, ErrClockScale},
		{"overflow", math.MaxInt64 / 2, 4, 0, ErrClockOverflow},
		{"max boundary", math.MaxInt64, 1, math.MaxInt64, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := TicksToNanos(tc.ticks, tc.scale)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err=%v want %v", err, tc.wantErr)
			}
			if err == nil && got != tc.want {
				t.Fatalf("got %d want %d", got, tc.want)
			}
		})
	}
}

func TestTimeNsRelativeTicks(t *testing.T) {
	got, err := TimeNs(1000, -500, DefaultTimecodeScaleNs)
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(500_000_000); got != want {
		t.Fatalf("got %d want %d", got, want)
	}
	if _, err := TimeNs(0, -1, DefaultTimecodeScaleNs); !errors.Is(err, ErrClockNegative) {
		t.Fatalf("negative result: %v", err)
	}
	if _, err := TimeNs(math.MaxInt64, 1, 1); !errors.Is(err, ErrClockOverflow) {
		t.Fatalf("overflow: %v", err)
	}
}

func TestMergeIntervals(t *testing.T) {
	in := []Interval{{10, 20}, {0, 5}, {15, 30}, {40, 40}, {35, 38}}
	got := MergeIntervals(in)
	want := []Interval{{0, 5}, {10, 30}, {35, 38}, {40, 40}}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	touching := MergeIntervalsTouching([]Interval{{0, 5}, {5, 9}})
	if len(touching) != 1 || touching[0] != (Interval{0, 9}) {
		t.Fatalf("touching merge got %v", touching)
	}
}

func TestOverlapsHalfOpen(t *testing.T) {
	if Overlaps(Interval{0, 10}, Interval{10, 20}) {
		t.Fatal("half-open intervals must not overlap at the boundary")
	}
	if !Overlaps(Interval{0, 10}, Interval{9, 20}) {
		t.Fatal("interior overlap not detected")
	}
	if !Overlaps(Interval{5, 5}, Interval{0, 10}) {
		t.Fatal("point inside interval not detected")
	}
	if Overlaps(Interval{10, 10}, Interval{0, 10}) {
		t.Fatal("point at exclusive end must not overlap")
	}
}
