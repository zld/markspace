package clock

import (
	"testing"

	"mediasync/internal/mserr"
)

func TestParseRateTokens(t *testing.T) {
	cases := []struct {
		token string
		rate  Rate
		mode  Mode
	}{
		{"24", Rate24, NDF},
		{"25", Rate25, NDF},
		{"29.97", Rate2997, NDF},
		{"29.97df", Rate2997, DF},
		{"29.97DF", Rate2997, DF},
		{"30", Rate30, NDF},
		{"50", Rate50, NDF},
		{"60", Rate60, NDF},
	}
	for _, c := range cases {
		rate, mode, err := ParseRate(c.token)
		if err != nil {
			t.Fatalf("ParseRate(%q): %v", c.token, err)
		}
		if rate != c.rate || mode != c.mode {
			t.Fatalf("ParseRate(%q)=%v,%v want %v,%v", c.token, rate, mode, c.rate, c.mode)
		}
	}
}

func TestParseRateRejects(t *testing.T) {
	for _, tok := range []string{"", "23", "31", "24df", "25df", "60df"} {
		if _, _, err := ParseRate(tok); !mserr.HasCode(err, mserr.UnsupportedRate) {
			t.Fatalf("ParseRate(%q) expected UnsupportedRate, got %v", tok, err)
		}
	}
}

func TestTimecodeNDF(t *testing.T) {
	// 00:00:01:00 at 25 fps = 90000 ticks.
	ticks, tc, err := ParseTimecode(Canonical, "00:00:01:00")
	if err != nil {
		t.Fatal(err)
	}
	if ticks != 90000 {
		t.Fatalf("ticks=%d want 90000", ticks)
	}
	if tc.Rate != Rate30 {
		t.Fatalf("default rate=%v", tc.Rate)
	}

	// Explicit 25 fps: 00:00:00:24 is the last frame before 1s.
	tc = Timecode{Hours: 0, Minutes: 0, Seconds: 0, Frames: 24, Rate: Rate25, Mode: NDF}
	got, err := tc.Ticks(Canonical)
	if err != nil {
		t.Fatal(err)
	}
	if got != 86400 { // 24 * 3600
		t.Fatalf("ticks=%d want 86400", got)
	}
}

func TestTimecodeDropFrame(t *testing.T) {
	// In drop-frame 29.97, 00:01:00;02 is the first valid label of minute 1.
	// Its frame number is 1800: the label skips 00 and 01 of minute 1.
	tc := Timecode{Hours: 0, Minutes: 1, Seconds: 0, Frames: 2, Rate: Rate2997, Mode: DF}
	got, err := tc.Ticks(Canonical)
	if err != nil {
		t.Fatal(err)
	}
	want, err := Canonical.FrameTick(1800, Rate2997)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("ticks=%d want %d", got, want)
	}
	// Labels stay monotonic across a drop boundary.
	before := Timecode{0, 0, 59, 29, Rate2997, DF}
	after := Timecode{0, 1, 0, 2, Rate2997, DF}
	bt, err := before.Ticks(Canonical)
	if err != nil {
		t.Fatal(err)
	}
	at, err := after.Ticks(Canonical)
	if err != nil {
		t.Fatal(err)
	}
	if at <= bt {
		t.Fatalf("drop boundary not monotonic: %d then %d", bt, at)
	}
}

func TestTimecodeDropFrameSkipsLabels(t *testing.T) {
	for _, label := range []string{"00:01:00;00", "00:01:00;01", "00:02:00;00", "00:02:00;01"} {
		if _, _, err := ParseTimecode(Canonical, label); !mserr.HasCode(err, mserr.DropFrameSkip) {
			t.Fatalf("%s expected DropFrameSkip, got %v", label, err)
		}
	}
	// Minute 10 is not skipped.
	if _, _, err := ParseTimecode(Canonical, "00:10:00;00"); err != nil {
		t.Fatalf("00:10:00;00 should be valid: %v", err)
	}
}

func TestTimecodeInvalid(t *testing.T) {
	cases := []string{
		"00:00:00",    // too few fields
		"00:60:00;00", // minute out of range
		"00:00:60:00", // second out of range
		"00:00:00:30", // frame 30 invalid for 30 fps label
		"aa:00:00:00", // non-numeric

		"00:00:00;00:00", // wrong field count
	}
	for _, s := range cases {
		if _, _, err := ParseTimecode(Canonical, s); err == nil {
			t.Fatalf("%q expected error", s)
		}
	}
}

func TestTimecodeRoundTrip24(t *testing.T) {
	// Every label at 24 fps maps back to its own frame index.
	for f := int64(0); f < 24*60; f++ {
		tc := Timecode{
			Hours:   int(f / (24 * 3600)),
			Minutes: int((f / (24 * 60)) % 60),
			Seconds: int((f / 24) % 60),
			Frames:  int(f % 24),
			Rate:    Rate24,
			Mode:    NDF,
		}
		got, err := tc.Ticks(Canonical)
		if err != nil {
			t.Fatalf("frame %d: %v", f, err)
		}
		want, _ := Canonical.FrameTick(f, Rate24)
		if got != want {
			t.Fatalf("frame %d ticks=%d want %d", f, got, want)
		}
	}
}

func TestTimecodeParseRoundtrip24NDF(t *testing.T) {
	// Parse of HH:MM:SS:FF at the default rate is 30fps NDF.
	ticks, tc, err := ParseTimecode(Canonical, "01:02:03:04")
	if err != nil {
		t.Fatal(err)
	}
	want, _ := Canonical.FrameTick(1*3600*30+2*60*30+3*30+4, Rate30)
	if ticks != want {
		t.Fatalf("ticks=%d want %d", ticks, want)
	}
	if tc.String() != "01:02:03:04" {
		t.Fatalf("String()=%q", tc.String())
	}
}
