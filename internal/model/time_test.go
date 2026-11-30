package model_test

import (
	"testing"

	"avpipe/internal/model"
)

func TestTicksToNSExact(t *testing.T) {
	cases := []struct {
		ticks int64
		ts    uint32
		want  int64
	}{
		{0, 90000, 0},
		{90000, 90000, model.NanoPerSecond},
		{48000, 48000, model.NanoPerSecond},
		{1, 1, model.NanoPerSecond},
		{3000, 90000, 33_333_333},
		{1, 3, 333_333_333},
	}
	for _, c := range cases {
		got, err := model.TicksToNS(c.ticks, c.ts)
		if err != nil {
			t.Fatalf("TicksToNS(%d,%d): %v", c.ticks, c.ts, err)
		}
		if got != c.want {
			t.Fatalf("TicksToNS(%d,%d) = %d, want %d", c.ticks, c.ts, got, c.want)
		}
	}
}

func TestTicksToNSRejectsBadInput(t *testing.T) {
	if _, err := model.TicksToNS(1, 0); err == nil {
		t.Fatal("zero timescale accepted")
	}
	if _, err := model.TicksToNS(-1, 90000); err == nil {
		t.Fatal("negative ticks accepted")
	}
	if _, err := model.TicksToNS(model.MaxSampleTicks+1, 90000); err == nil {
		t.Fatal("oversized ticks accepted")
	}
}

func TestWrapSpan(t *testing.T) {
	span, err := model.WrapSpanNS(90000)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := model.TicksToNS(1<<32, 90000)
	if span != want {
		t.Fatalf("wrap span = %d, want %d", span, want)
	}
}

func TestSampleKeyStringStable(t *testing.T) {
	k := model.SampleKey{TrackID: 2, SampleIndex: 7, RawNS: 123, InputOffset: 456}
	if k.String() != "2:7:123:456" {
		t.Fatalf("key string = %q", k.String())
	}
}

func TestNSToTicksRoundTrips(t *testing.T) {
	for _, ts := range []uint32{1, 1000, 48000, 90000} {
		ns, err := model.TicksToNS(int64(ts), ts)
		if err != nil {
			t.Fatal(err)
		}
		ticks, err := model.NSToTicks(ns, ts)
		if err != nil {
			t.Fatal(err)
		}
		if ticks != int64(ts) {
			t.Fatalf("timescale %d round trip = %d ticks", ts, ticks)
		}
	}
}
