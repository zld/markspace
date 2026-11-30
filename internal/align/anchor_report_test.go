package align

import "testing"

func TestAnchorDriftIsMeasuredAgainstFMP4(t *testing.T) {
	// The RTP clock says 2s but the fMP4 time is 1.5s: the report must show
	// the 0.5s disagreement and leave the fMP4 time untouched.
	anchors := []Anchor{
		{RTPTimestamp: 90_000, MediaNS: 1_000_000_000, ClockRate: 90_000},
		{RTPTimestamp: 180_000, MediaNS: 1_500_000_000, ClockRate: 90_000},
	}
	rep, err := CheckAnchors(anchors, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Checks[1].MediaNS != 1_500_000_000 {
		t.Fatal("fMP4 time was rewritten by the anchor")
	}
	if rep.Checks[1].DeltaNS != 500_000_000 || rep.Checks[1].WithinTolerance {
		t.Fatalf("drift not reported: %+v", rep.Checks[1])
	}
}
