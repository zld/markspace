package media

import (
	"testing"

	"rtrepair/internal/clock"
)

func TestOpusDurations(t *testing.T) {
	cases := []struct {
		name string
		toc  byte
		want clock.Rat
	}{
		{"NB 10ms mono code0", 0x00, clock.New(10, 1000)},
		{"NB 20ms", 0x20, clock.New(20, 1000)}, // config 4
		{"MB 40ms", 0x40, clock.New(40, 1000)}, // config 8
		{"hybrid config12 WB10", 0x60, clock.New(10, 1000)},
		{"CELT 2.5ms", 0x80, clock.New(25, 10000)}, // config 16
		{"CELT 5ms", 0xA0, clock.New(5, 1000)},     // config 20
		{"FB 20ms", 0xF8, clock.New(20, 1000)},     // config 31
		{"two frames code3 doubles", 0x03, clock.New(20, 1000)},
		{"two CELT frames code2", 0x82, clock.New(5, 1000)},
	}
	for _, c := range cases {
		if got := OpusPacketDuration(c.toc); got.Cmp(c.want) != 0 {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
}

func TestAACDuration(t *testing.T) {
	// 1024 samples @44100 Hz, exact fraction, no float
	got := AACFrameDuration(1024, 44100)
	want := clock.New(1024, 44100)
	if got.Cmp(want) != 0 {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestTicksIntegral(t *testing.T) {
	d := AACFrameDuration(1024, 44100)
	if v, ok := Ticks(d, 44100); !ok || v != 1024 {
		t.Fatalf("aac ticks = %d, %v", v, ok)
	}
	if v, ok := Ticks(clock.New(10, 1000), 48000); !ok || v != 480 {
		t.Fatalf("opus ticks = %d, %v", v, ok)
	}
	// 1/1000 s at 44100 Hz = 44.1 ticks: cannot be represented integrally
	if _, ok := Ticks(clock.New(1, 1000), 44100); ok {
		t.Fatal("fractional ticks must be flagged")
	}
}
