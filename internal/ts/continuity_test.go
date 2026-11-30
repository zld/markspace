package ts

import (
	"testing"

	"tsregress/internal/fault"
)

func pkt(pid int, cc uint8, payload bool, discont bool, pcr *uint64, ordinal uint64) Packet {
	p := Packet{
		Ordinal: ordinal, Offset: int64(ordinal) * PacketSize,
		SyncOK: true, Known: true, PID: pid, CC: cc, HasPayload: payload,
	}
	if !payload {
		p.HasAdapt = true
		p.Discontinuity = discont
		if pcr != nil {
			p.PCRKnown = true
			p.PCR = *pcr
		}
	} else if discont {
		p.HasAdapt = true
		p.Discontinuity = true
	}
	return p
}

func countCode(evs []fault.Event, code fault.Code) int {
	n := 0
	for _, e := range evs {
		if e.Code == code {
			n++
		}
	}
	return n
}

func TestContinuityDuplicateOnce(t *testing.T) {
	c := NewContinuity(ScanOptions{})
	c.Observe(pkt(0x100, 0, true, false, nil, 0))
	c.Observe(pkt(0x100, 1, true, false, nil, 1))
	c.Observe(pkt(0x100, 1, true, false, nil, 2)) // duplicate
	c.Observe(pkt(0x100, 2, true, false, nil, 3))
	st := c.Stats()
	if st.Duplicates != 1 {
		t.Fatalf("duplicates = %d, want 1", st.Duplicates)
	}
	if got := countCode(c.Events(), fault.CodeCCDuplicate); got != 1 {
		t.Fatalf("duplicate events = %d", got)
	}
}

func TestContinuityGapVsJump(t *testing.T) {
	c := NewContinuity(ScanOptions{})
	c.Observe(pkt(0x100, 0, true, false, nil, 0))
	c.Observe(pkt(0x100, 4, true, false, nil, 1)) // 3 values missing -> gap
	c.Observe(pkt(0x100, 6, true, false, nil, 2)) // 1 value missing -> jump
	// Counter moves backwards: 6 -> 2 is +12 mod 16, a jump.
	c.Observe(pkt(0x100, 2, true, false, nil, 3))
	st := c.Stats()
	if st.Gaps != 1 || st.GapPackets != 3 {
		t.Fatalf("gap stats = %+v", st)
	}
	if st.Jumps != 2 {
		t.Fatalf("jump stats = %+v", st)
	}
	if countCode(c.Events(), fault.CodeCCGap) != 1 || countCode(c.Events(), fault.CodeCCJump) != 2 {
		t.Fatalf("events = %+v", c.Events())
	}
}

func TestContinuityDiscontinuityIndicator(t *testing.T) {
	c := NewContinuity(ScanOptions{})
	c.Observe(pkt(0x100, 0, true, false, nil, 0))
	c.Observe(pkt(0x100, 9, false, true, nil, 1))
	if countCode(c.Events(), fault.CodeCCDiscontinuity) != 1 {
		t.Fatalf("events = %+v", c.Events())
	}
	// After the splice, continuity resumes from 9 -> 10 with no anomaly.
	c.Observe(pkt(0x100, 10, true, false, nil, 2))
	if len(c.Events()) != 1 {
		t.Fatalf("unexpected events %+v", c.Events())
	}
}

func TestContinuityPayloadlessRepeat(t *testing.T) {
	c := NewContinuity(ScanOptions{})
	c.Observe(pkt(0x100, 5, true, false, nil, 0))
	c.Observe(pkt(0x100, 5, false, false, nil, 1)) // legal: no payload repeats
	if len(c.Events()) != 0 {
		t.Fatalf("unexpected events %+v", c.Events())
	}
	c.Observe(pkt(0x100, 6, true, false, nil, 2))
	if len(c.Events()) != 0 {
		t.Fatalf("unexpected events %+v", c.Events())
	}
}

func TestPCRWrapMonotonic(t *testing.T) {
	a := NewPCRAnalyzer(0x100, ScanOptions{})
	mod := uint64(1) << 33
	seq := []uint64{mod - 90000, mod - 45000, mod - 1, 45000, 90000}
	var prev int64 = -1
	for i, raw := range seq {
		p := pkt(0x100, 0, false, false, &raw, uint64(i))
		a.Observe(p)
		if a.lastNS <= prev {
			t.Fatalf("time did not increase at %d: %d after %d", i, a.lastNS, prev)
		}
		prev = a.lastNS
	}
	st := a.Stats()
	if st.Wraps != 1 || st.Overflows != 0 {
		t.Fatalf("stats = %+v", st)
	}
	if countCode(a.Events(), fault.CodePCRWrap) != 1 {
		t.Fatalf("events = %+v", a.Events())
	}
}

func TestPCROverflowIsError(t *testing.T) {
	a := NewPCRAnalyzer(0x100, ScanOptions{})
	big := uint64(1) << 34 // beyond the modulus
	p := pkt(0x100, 0, false, false, &big, 0)
	if a.Observe(p) {
		t.Fatal("overflowing PCR accepted")
	}
	if a.Stats().Overflows != 1 {
		t.Fatalf("stats = %+v", a.Stats())
	}
	if countCode(a.Events(), fault.CodePCROverflow) != 1 {
		t.Fatalf("events = %+v", a.Events())
	}
}

func TestPCRRegression(t *testing.T) {
	a := NewPCRAnalyzer(0x100, ScanOptions{})
	r1 := uint64(900000)
	r2 := uint64(450000)
	a.Observe(pkt(0x100, 0, false, false, &r1, 0))
	a.Observe(pkt(0x100, 0, false, false, &r2, 1))
	if countCode(a.Events(), fault.CodePCRRegressive) != 1 {
		t.Fatalf("events = %+v", a.Events())
	}
}
