package internal

import (
	"testing"

	"github.com/pion/rtp"
)

func TestSharedClockExactConversion(t *testing.T) {
	c := NewClock()
	// 90 kHz value maps onto itself with no rounding.
	tick := c.Convert(1799, SharedClockRate)
	if tick.Ticks != 1799 || tick.Round != RoundExact {
		t.Errorf("exact conversion got ticks=%d round=%s", tick.Ticks, tick.Round)
	}
}

func TestSharedClockRecordsRounding(t *testing.T) {
	c := NewClock()
	// 96 kHz -> 90 kHz is not integral: 1119 * 90000 / 96000 = 1049.0625.
	tick := c.Convert(1119, 96000)
	if tick.Round != RoundDown {
		t.Errorf("round = %s, want down", tick.Round)
	}
	if tick.Ticks != 1049 {
		t.Errorf("ticks = %d, want 1049", tick.Ticks)
	}
	if tick.ErrPpm == 0 || !tick.NegErr {
		t.Errorf("residual error not recorded: ppm=%d neg=%v", tick.ErrPpm, tick.NegErr)
	}
	// The exact rational value is preserved and the input is never rewritten.
	if tick.Exact.Num != 1119*SharedClockRate || tick.Exact.Den != 96000 {
		t.Errorf("exact rational = %s, want %d/96000", tick.Exact, 1119*SharedClockRate)
	}
}

func TestSharedClockUpwardQuantize(t *testing.T) {
	c := NewClock()
	up := c.Quantize(Rational{Num: 1119 * SharedClockRate, Den: 96000}, true)
	down := c.Quantize(Rational{Num: 1119 * SharedClockRate, Den: 96000}, false)
	if up.Ticks != down.Ticks+1 {
		t.Errorf("up/down should differ by one tick: %d vs %d", up.Ticks, down.Ticks)
	}
	if up.Round != RoundUp || down.Round != RoundDown {
		t.Errorf("rounding dirs wrong: up=%s down=%s", up.Round, down.Round)
	}
}

func TestRTPAdapterWraparoundAndClock(t *testing.T) {
	a := NewRTPClockAdapter(42)
	pk := func(ts uint32) *rtp.Packet {
		return &rtp.Packet{Header: rtp.Header{SSRC: 42, Timestamp: ts, PayloadType: 96}}
	}
	if _, err := a.Observe(pk(0xFFFFFFF0)); err != nil {
		t.Fatal(err)
	}
	delta, err := a.Observe(pk(16)) // wrapped forward by 32 ticks
	if err != nil {
		t.Fatal(err)
	}
	if delta != 32 {
		t.Errorf("wrap delta = %d, want 32", delta)
	}
	tick, err := a.RelativeTicks(pk(32), 0)
	if err != nil {
		t.Fatal(err)
	}
	// Relative timestamp 0x32 - 0xFFFFFFF0 wraps to 48; 90 kHz is exact.
	if tick.Ticks != 48 || tick.Round != RoundExact {
		t.Errorf("relative ticks = %d round=%s, want 48 exact", tick.Ticks, tick.Round)
	}
	// A foreign SSRC must be rejected rather than silently aligned.
	foreign := &rtp.Packet{Header: rtp.Header{SSRC: 99}}
	if _, err := a.Observe(foreign); err == nil {
		t.Error("foreign SSRC was accepted")
	}
}

func TestRTPMarshalRoundTrip(t *testing.T) {
	a := NewRTPClockAdapter(7)
	pkt := &rtp.Packet{Header: rtp.Header{SSRC: 7, Timestamp: 12345, Version: 2}}
	raw, err := a.MarshalPacket(pkt)
	if err != nil {
		t.Fatal(err)
	}
	var decoded rtp.Packet
	if err := decoded.Unmarshal(raw); err != nil {
		t.Fatal(err)
	}
	if decoded.Timestamp != 12345 || decoded.SSRC != 7 {
		t.Errorf("round trip lost timestamp/ssrc: %d/%d", decoded.Timestamp, decoded.SSRC)
	}
}
