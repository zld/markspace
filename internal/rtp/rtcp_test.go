package ing

import (
	"encoding/binary"
	"testing"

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
	raw := make([]byte, 28)
	raw[0] = 0x80
	raw[1] = 200
	binary.BigEndian.PutUint16(raw[2:], 6)
	binary.BigEndian.PutUint32(raw[4:], 9)
	binary.BigEndian.PutUint64(raw[8:], origin)
	binary.BigEndian.PutUint32(raw[16:], 1234)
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

func buildSR(ssrc uint32, ntp uint64, rtpTime uint32) []byte {
	b := make([]byte, 28)
	b[0] = 0x80
	b[1] = 200
	binary.BigEndian.PutUint16(b[2:], 6)
	binary.BigEndian.PutUint32(b[4:], ssrc)
	binary.BigEndian.PutUint64(b[8:], ntp)
	binary.BigEndian.PutUint32(b[16:], rtpTime)
	return b
}

func buildReceiverReport() []byte {
	b := make([]byte, 8)
	b[0] = 0x80
	b[1] = 201 // receiver report
	binary.BigEndian.PutUint16(b[2:], 1)
	return b
}

func TestParseRTCPCompoundSkipsNonSender(t *testing.T) {
	ntp := NanosToNTP(1_700_000_000_000_000_000)
	raw := append(buildReceiverReport(), buildSR(11, ntp, 500)...)
	rep, err := ParseRTCP(raw, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Senders) != 1 || rep.Senders[0].SSRC != 11 || rep.Senders[0].RTPTime != 500 {
		t.Fatalf("senders = %+v", rep.Senders)
	}
}

func TestParseRTCPMalformed(t *testing.T) {
	cases := map[string][]byte{
		"truncated header":  {0x80, 0xc8},
		"bad version":       {0x40, 0xc8, 0, 1},
		"length overruns":   {0x80, 0xc8, 0, 99},
		"length too short":  {0x80, 0xc8, 0, 0},
		"sr too short":      {0x80, 0xc8, 0, 2, 0, 0, 0, 1, 0, 0, 0, 0},
		"declares reports":  {0x81, 0xc8, 0, 6, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
	}
	for name, raw := range cases {
		if _, err := ParseRTCP(raw, 0); core.CodeOf(err) != core.CodeRTCPInvalid {
			t.Errorf("%s: code = %q, want %q", name, core.CodeOf(err), core.CodeRTCPInvalid)
		}
	}
}

func TestParseRTCPWithoutSenderIsUnassociated(t *testing.T) {
	if _, err := ParseRTCP(buildReceiverReport(), 0); core.CodeOf(err) != core.CodeRTCPUnassociated {
		t.Fatalf("code = %q, want %q", core.CodeOf(err), core.CodeRTCPUnassociated)
	}
}
