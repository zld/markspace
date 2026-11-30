package align

import (
	"testing"

	"avcheck/internal/fault"
)

func TestRTPRoundTrip(t *testing.T) {
	pkt := BuildRTPPacket(7, 90_000, "anchor-0")
	raw, err := EncodeRTP(pkt)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseRTP(raw)
	if err != nil {
		t.Fatal(err)
	}
	if back.Timestamp != 90_000 || back.SequenceNumber != 7 || string(back.Payload) != "anchor-0" {
		t.Fatalf("decoded %+v", back)
	}
	if _, err := ParseRTP([]byte{0x80}); err == nil {
		t.Fatal("short packet accepted")
	}
}

func TestCheckAnchorsValid(t *testing.T) {
	anchors := []Anchor{
		{RTPTimestamp: 90_000, MediaNS: 1_000_000_000, ClockRate: 90_000},
		{RTPTimestamp: 180_000, MediaNS: 2_000_000_000, ClockRate: 90_000},
	}
	rep, err := CheckAnchors(anchors, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.AllValid || rep.MaxDeltaNS != 0 {
		t.Fatalf("report %+v", rep)
	}
}

func TestCheckAnchorsMismatchIsReportedNotApplied(t *testing.T) {
	anchors := []Anchor{
		{RTPTimestamp: 90_000, MediaNS: 1_000_000_000, ClockRate: 90_000},
		{RTPTimestamp: 180_000, MediaNS: 1_500_000_000, ClockRate: 90_000},
	}
	rep, err := CheckAnchors(anchors, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if rep.AllValid {
		t.Fatal("mismatch not flagged")
	}
	if rep.Checks[1].MappedNS != 2_000_000_000 {
		t.Fatalf("fMP4 time was altered: %+v", rep.Checks[1])
	}
	if rep.Checks[1].DeltaNS != 500_000_000 {
		t.Fatalf("delta = %d", rep.Checks[1].DeltaNS)
	}
}

func TestCheckAnchorsRejectsBadInput(t *testing.T) {
	if _, err := CheckAnchors(nil, 0); err == nil {
		t.Fatal("no anchors accepted")
	} else if r, _ := fault.ReasonOf(err); r != fault.ReasonAnchorMismatch {
		t.Fatalf("reason = %q", r)
	}
	bad := []Anchor{{RTPTimestamp: 1, MediaNS: 0, ClockRate: 0}}
	if _, err := CheckAnchors(bad, 0); err == nil {
		t.Fatal("zero clock accepted")
	}
	mixed := []Anchor{
		{RTPTimestamp: 1, ClockRate: 90000},
		{RTPTimestamp: 2, ClockRate: 48000},
	}
	if _, err := CheckAnchors(mixed, 0); err == nil {
		t.Fatal("mixed clocks accepted")
	}
}

func TestCheckAnchorsHandlesRollover(t *testing.T) {
	anchors := []Anchor{
		{RTPTimestamp: 0xfffffff0, MediaNS: 0, ClockRate: 90000},
		{RTPTimestamp: 0x00000010, MediaNS: 32 * 11111, ClockRate: 90000},
	}
	rep, err := CheckAnchors(anchors, 20000)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.AllValid {
		t.Fatalf("rollover rejected: %+v", rep)
	}
}
