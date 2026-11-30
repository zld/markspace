package media

import (
	"errors"
	"math"
	"testing"
)

func TestScaleToNanos(t *testing.T) {
	cases := []struct {
		name string
		v    int64
		ts   uint32
		want int64
	}{
		{"90k one second", 90000, 90000, NanoPerSecond},
		{"48k one second", 48000, 48000, NanoPerSecond},
		{"nearest even rounding", 1, 3, 333333333}, // 1/3 s, rem*2 < ts
		{"exact half rounds up", 3, 2, 1_500_000_000},
		{"truncation", 1, 4, 250000000},
		{"44.1k sample", 44100, 44100, NanoPerSecond},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ScaleToNanos(c.v, c.ts)
			if err != nil || got != c.want {
				t.Fatalf("got %d, err %v; want %d", got, err, c.want)
			}
			back, err := NanosToScale(got, c.ts)
			if err != nil || back != c.v {
				t.Fatalf("round trip got %d, err %v; want %d", back, err, c.v)
			}
		})
	}
	if _, err := ScaleToNanos(1, 0); !errors.Is(err, ErrZeroTimescale) {
		t.Fatalf("zero timescale: %v", err)
	}
	if _, err := ScaleToNanos(-5, 1000); !errors.Is(err, ErrInvalidDuration) {
		t.Fatalf("negative value: %v", err)
	}
	if _, err := ScaleToNanos(math.MaxInt64, 2); !errors.Is(err, ErrOverflow) {
		t.Fatalf("overflow not detected: %v", err)
	}
}

func TestDecimalSeconds(t *testing.T) {
	good := map[string]int64{
		"10":          10 * NanoPerSecond,
		"9.9":         9_900_000_000,
		"0.002":       2_000_000,
		"1.000000001": 1_000_000_001,
		"3.5":         3_500_000_000,
	}
	for in, want := range good {
		got, err := DecimalSecondsToNanos(in)
		if err != nil || got != want {
			t.Fatalf("%q => %d, %v; want %d", in, got, err, want)
		}
	}
	bad := []string{"", "-1", "0", "0.0000000001", "1.2.3", "abc", "-", "1e3"}
	for _, in := range bad {
		if _, err := DecimalSecondsToNanos(in); !errors.Is(err, ErrInvalidDuration) {
			t.Fatalf("%q expected invalid duration, got %v", in, err)
		}
	}
}

func TestTimelineDrift(t *testing.T) {
	// timescale 30000, 1001-unit segments (classic 29.97fps): the exact
	// rational timeline must stay within the 1ms drift budget.
	tl, err := NewTimeline(30000)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		if _, err := tl.Add(int64(i), 1001); err != nil {
			t.Fatalf("segment %d: %v", i, err)
		}
	}
	if tl.DriftNanos() > MaxTimelineDriftNanos {
		t.Fatalf("drift %d > %d", tl.DriftNanos(), MaxTimelineDriftNanos)
	}
	if len(tl.Segments()) != 1000 {
		t.Fatalf("segment count %d", len(tl.Segments()))
	}
}

func TestTimelineRejectsBadInput(t *testing.T) {
	if _, err := NewTimeline(0); !errors.Is(err, ErrZeroTimescale) {
		t.Fatal(err)
	}
	tl, _ := NewTimeline(90000)
	if _, err := tl.Add(0, 0); !errors.Is(err, ErrInvalidDuration) {
		t.Fatalf("zero duration: %v", err)
	}
	if _, err := tl.Add(1, -3); !errors.Is(err, ErrInvalidDuration) {
		t.Fatalf("negative duration: %v", err)
	}
}

func TestTimelineOverflow(t *testing.T) {
	tl, _ := NewTimeline(1)
	_, err := tl.Add(0, math.MaxInt64)
	if !errors.Is(err, ErrOverflow) {
		t.Fatalf("expected overflow, got %v", err)
	}
}

func TestLocatableError(t *testing.T) {
	err := Locate("parse", Location{Path: "a.m3u8", Line: 7}, ErrInvalidDuration, "bad EXTINF")
	if !errors.Is(err, ErrInvalidDuration) {
		t.Fatal("unwrap failed")
	}
	if got := err.Error(); got != "parse at a.m3u8:7: bad EXTINF: invalid duration" {
		t.Fatalf("message: %q", got)
	}
	le, ok := AsLocatable(err)
	if !ok || le.Loc.Line != 7 {
		t.Fatal("AsLocatable failed")
	}
	if (Location{Path: "f", SegmentSeq: 3}).String() != "f#segment 3" {
		t.Fatal("offset location render")
	}
}
