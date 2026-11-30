package ing

import (
	"testing"

	"github.com/pion/rtcp"

	"regress/internal"
)

func TestNTPRoundTrip(t *testing.T) {
	for _, ns := range []int64{0, 1_000_000_000, 1_700_000_000_000_000_000, 123456789} {
		ntp := NanosToNTP(ns)
		back, err := NTPToNanos(ntp)
		if err != nil {
			t.Fatalf("NTPToNanos(%d): %v", ntp, err)
		}
		// The low 32 bits give sub-nanosecond resolution; allow 2 ns of
		// truncation from fixed-point rounding.
		if back-ns > 2 || ns-back > 2 {
			t.Fatalf("round trip %d -> %d", ns, back)
		}
	}
}

func TestNTPBeforeUnixEpochIsReported(t *testing.T) {
	// 1 second after the NTP epoch is 1900, before Unix time.
	if ns, err := NTPToNanos(uint64(1) << 32); err != nil || ns >= 0 {
		t.Fatalf("pre-epoch ns = %d, err = %v", ns, err)
	}
	sr := SenderInfo{SSRC: 1, NTPTime: uint64(1) << 32, RTPTime: 0}
	rate, _ := core.NewRational(90000, 1)
	if _, err := Calibrate(sr, rate); core.CodeOf(err) != core.CodeTimebaseInvalid {
		t.Fatalf("code = %q, want %q", core.CodeOf(err), core.CodeTimebaseInvalid)
	}
}

func TestCalibrateAndRTPToNanos(t *testing.T) {
	// Sender report at Unix 1_700_000_000 s, RTP time 90000 (one second in).
	originNs := int64(1_700_000_000) * 1_000_000_000
	sr := SenderInfo{SSRC: 42, NTPTime: NanosToNTP(originNs), RTPTime: 90000}
	rate, _ := core.NewRational(90000, 1)
	m, err := Calibrate(sr, rate)
	if err != nil {
		t.Fatal(err)
	}
	// RTP time equal to the anchor maps to the anchor.
	got, err := m.RTPToNanos(90000)
	if err != nil {
		t.Fatal(err)
	}
	if got != originNs {
		t.Fatalf("anchor = %d, want %d", got, originNs)
	}
	// One second later in RTP time maps one second later on the timeline.
	got, _ = m.RTPToNanos(180000)
	if got != originNs+1_000_000_000 {
		t.Fatalf("+1s = %d", got)
	}
	// RTP timestamp wraparound near 2^32 is handled by signed distance.
	anchor := uint32(0xfffffff0)
	m2, _ := Calibrate(SenderInfo{SSRC: 7, NTPTime: NanosToNTP(originNs), RTPTime: anchor}, rate)
	wrapped := anchor + 90000 // crosses the 32-bit boundary
	got, _ = m2.RTPToNanos(wrapped)
	if got != originNs+1_000_000_000 {
		t.Fatalf("wrap = %d, want %d", got, originNs+1_000_000_000)
	}
}

func TestCalibrateRejectsBadRateAndZeroNTP(t *testing.T) {
	if _, err := Calibrate(SenderInfo{SSRC: 1, NTPTime: 1}, core.Rational{}); core.CodeOf(err) != core.CodeTimebaseInvalid {
		t.Fatalf("code = %q", core.CodeOf(err))
	}
	rate, _ := core.NewRational(90000, 1)
	if _, err := Calibrate(SenderInfo{SSRC: 1, NTPTime: 0}, rate); core.CodeOf(err) != core.CodeRTCPInvalid {
		t.Fatalf("zero NTP code = %q", core.CodeOf(err))
	}
}

func TestParseRTCP(t *testing.T) {
	origin := NanosToNTP(1_700_000_000_000_000_000)
	sr := &rtcp.SenderReport{SSRC: 9, NTPTime: origin, RTPTime: 1234}
	raw, err := sr.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	rep, err := ParseRTCP(raw, 512)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Senders) != 1 {
		t.Fatalf("senders = %d", len(rep.Senders))
	}
	if rep.Senders[0].SSRC != 9 || rep.Senders[0].NTPTime != origin || rep.Senders[0].Offset != 512 {
		t.Fatalf("sender = %+v", rep.Senders[0])
	}
}

func TestParseRTCPInvalid(t *testing.T) {
	if _, err := ParseRTCP([]byte{0xff, 0xff, 0xff}, 0); core.CodeOf(err) != core.CodeRTCPInvalid {
		t.Fatalf("code = %q", core.CodeOf(err))
	}
}

func TestUnwrap32(t *testing.T) {
	ref := uint64(0xfffffff0)
	if got := Unwrap32(0x10, ref); got != 0x100000000+0x10 {
		t.Fatalf("unwrap = 0x%x", got)
	}
	if got := Unwrap32(0xffffffe0, 0x100000010); got != 0xffffffe0 {
		t.Fatalf("unwrap prev = 0x%x", got)
	}
}
