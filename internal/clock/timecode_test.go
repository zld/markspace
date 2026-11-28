package clock

import (
	"errors"
	"math"
	"testing"
)

func TestParseRate(t *testing.T) {
	cases := map[string]Rate{
		"24":         {24, 1},
		"25":         {25, 1},
		"29.97":      {30000, 1001},
		"30000/1001": {30000, 1001},
		"50":         {50, 1},
		"59.94":      {60000, 1001},
		"23.976":     {24000, 1001},
		"1000/33":    {1000, 33},
	}
	for in, want := range cases {
		got, err := ParseRate(in)
		if err != nil {
			t.Fatalf("ParseRate(%q): %v", in, err)
		}
		if got != want {
			t.Errorf("ParseRate(%q)=%v want %v", in, got, want)
		}
	}
	for _, bad := range []string{"", "abc", "0", "0/1", "7/0", "-1"} {
		if _, err := ParseRate(bad); err == nil {
			t.Errorf("ParseRate(%q) expected error", bad)
		} else if CodeOf(err) != CodeBadRate {
			t.Errorf("ParseRate(%q) code=%s", bad, CodeOf(err))
		}
	}
}

func TestFrameToNanosRational(t *testing.T) {
	// 29.97: one hour contains exactly 30000*3600/1001 frames; the
	// nanosecond value is exact to the frame.
	r := Rate2997
	// 107892 = 1h drop-frame label; 107892*1001/30000 s = 3599.9964 s.
	got, err := r.FrameToNanos(107892)
	if err != nil {
		t.Fatal(err)
	}
	if want := divRound(107892*1001*Second, 30000); got != want {
		t.Fatalf("one hour=%d want %d", got, want)
	}
	for _, rate := range []Rate{Rate24, Rate25, Rate2997, Rate50} {
		for frame := int64(0); frame < 5000; frame++ {
			ns, err := rate.FrameToNanos(frame)
			if err != nil {
				t.Fatal(err)
			}
			back, err := rate.NanosToFrame(ns)
			if err != nil {
				t.Fatal(err)
			}
			if back != frame {
				t.Fatalf("rate %s frame %d -> %d ns -> frame %d", rate, frame, ns, back)
			}
		}
	}
}

func TestFrameRateMonotonic(t *testing.T) {
	for _, rate := range []Rate{Rate24, Rate25, Rate2997, Rate50} {
		prev := int64(-1)
		for frame := int64(0); frame < 10000; frame++ {
			ns, _ := rate.FrameToNanos(frame)
			if ns <= prev {
				t.Fatalf("rate %s not strictly increasing at frame %d", rate, frame)
			}
			prev = ns
		}
	}
}

func TestFrameToNanosErrors(t *testing.T) {
	if _, err := (Rate{0, 1}).FrameToNanos(1); CodeOf(err) != CodeBadRate {
		t.Errorf("bad rate code=%s", CodeOf(err))
	}
	if _, err := Rate25.FrameToNanos(-1); CodeOf(err) != CodeNegative {
		t.Errorf("negative code=%s", CodeOf(err))
	}
	if _, err := Rate25.FrameToNanos(math.MaxInt64 / 2); CodeOf(err) != CodeOverflow {
		t.Errorf("overflow code=%s", CodeOf(err))
	}
	if _, err := Rate25.NanosToFrame(-5); CodeOf(err) != CodeNegative {
		t.Errorf("nanos negative code=%s", CodeOf(err))
	}
}

func TestDropFrameLabels(t *testing.T) {
	// The first minute of drop-frame skips labels ;00 and ;01.
	if _, err := DropFrameToFrames(0, 1, 0, 0); CodeOf(err) != CodeDropFrame {
		t.Fatalf("expected dropped label error, got %v", err)
	}
	if _, err := DropFrameToFrames(0, 1, 0, 2); err != nil {
		t.Fatalf("00:01:00;02 should be valid: %v", err)
	}
	// Minute 10 is not dropped.
	if _, err := DropFrameToFrames(0, 10, 0, 0); err != nil {
		t.Fatalf("00:10:00;00 should be valid: %v", err)
	}
	// 00:01:00;02 is frame 1800.
	f, err := DropFrameToFrames(0, 1, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if f != 1800 {
		t.Fatalf("frame=%d want 1800", f)
	}
	// Round trip frame -> label -> frame across a wide range.
	for _, frame := range []int64{0, 1, 1799, 1800, 17982, 17983, 107892, 2589407} {
		h, m, s, ff, err := FramesToDropFrame(frame)
		if err != nil {
			t.Fatal(err)
		}
		back, err := DropFrameToFrames(h, m, s, ff)
		if err != nil {
			t.Fatalf("frame %d -> %02d:%02d:%02d;%02d: %v", frame, h, m, s, ff, err)
		}
		if back != frame {
			t.Fatalf("frame %d round-trip got %d via %02d:%02d:%02d;%02d", frame, back, h, m, s, ff)
		}
	}
}

func TestParseTimecode(t *testing.T) {
	tc, err := ParseTimecode("01:00:00:00", Rate25)
	if err != nil {
		t.Fatal(err)
	}
	if tc.Frames != 90000 {
		t.Fatalf("frames=%d want 90000", tc.Frames)
	}
	tc, err = ParseTimecode("00:00:10;00", Rate2997)
	if err != nil {
		t.Fatal(err)
	}
	if tc.Frames != 300 || !tc.DropFlag {
		t.Fatalf("df frames=%d drop=%v", tc.Frames, tc.DropFlag)
	}
	if _, err := ParseTimecode("00:00:00;00", Rate25); CodeOf(err) != CodeBadRate {
		t.Errorf("dropframe on 25fps code=%s", CodeOf(err))
	}
	for _, bad := range []string{"", "1:2:3:4", "00:00:00", "00:60:00:00", "00:00:00:25", "aa:00:00:00"} {
		if _, err := ParseTimecode(bad, Rate25); err == nil {
			t.Errorf("ParseTimecode(%q) expected error", bad)
		}
	}
	if _, err := ParseTimecode("00:00:00:25", Rate25); CodeOf(err) != CodeFieldRange {
		t.Errorf("frame range code=%s", CodeOf(err))
	}
	if _, err := ParseTimecode("24:00:00:00", Rate25); CodeOf(err) != CodeFieldRange {
		t.Errorf("hour range code=%s", CodeOf(err))
	}
}

func TestFromComponents(t *testing.T) {
	ns, err := FromComponents(1, 2, 3, 4)
	if err != nil {
		t.Fatal(err)
	}
	if ns != (3600+120+3)*Second+4_000_000 {
		t.Fatalf("ns=%d", ns)
	}
	if _, err := FromComponents(0, 0, 0, 1000); CodeOf(err) != CodeFieldRange {
		t.Errorf("millis code=%s", CodeOf(err))
	}
	if _, err := FromComponents(-1, 0, 0, 0); CodeOf(err) != CodeNegative {
		t.Errorf("negative code=%s", CodeOf(err))
	}
}

func TestErrorModel(t *testing.T) {
	err := At(CodeTruncated, ErrTruncated, 17, 3, "cue cut")
	if !errors.Is(err, ErrTruncated) {
		t.Fatal("errors.Is should match sentinel")
	}
	if OffsetOf(err) != 17 || LineOf(err) != 3 {
		t.Fatalf("offset=%d line=%d", OffsetOf(err), LineOf(err))
	}
	wrapped := Wrap(CodeManifest, err)
	if !errors.Is(wrapped, ErrTruncated) {
		t.Fatal("wrapped should preserve sentinel")
	}
	if OffsetOf(wrapped) != 17 {
		t.Fatalf("wrapped offset=%d", OffsetOf(wrapped))
	}
	if CodeOf(nil) != "" {
		t.Fatal("nil code should be empty")
	}
}
