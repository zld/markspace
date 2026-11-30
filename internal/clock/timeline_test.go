package clock

import (
	"testing"

	"github.com/pion/rtp"
)

func TestExpandU32Wraparound(t *testing.T) {
	// timestamps straddle the 2^32 boundary
	prev := uint64(0xFFFFFFFF) - 10
	cur := uint32(12)
	next, wrap, err := ExpandU32(prev, cur)
	if err != nil || !wrap {
		t.Fatalf("wrap not detected: next=%d wrap=%v err=%v", next, wrap, err)
	}
	if want := prev + 23; next != want {
		t.Fatalf("expanded = %d, want %d", next, want)
	}
	// ordinary forward step, no wrap
	next, wrap, err = ExpandU32(1000, 1040)
	if err != nil || wrap || next != 1040 {
		t.Fatalf("in-order step wrong: %d %v %v", next, wrap, err)
	}
	// implausible jump must be rejected rather than misread as a wrap
	if _, _, err := ExpandU32(0, MaxDropout+10); err != ErrJump {
		t.Fatalf("large jump err = %v, want ErrJump", err)
	}
}

func TestExpandU16MatchesPionSequencer(t *testing.T) {
	const start = uint16(65530)
	seq := rtp.NewFixedSequencer(start) // first Next() returns start
	var expanded uint64 = uint64(start)
	var wrapsSeen int
	for i := 0; i < 70000; i++ {
		raw := seq.NextSequenceNumber()
		got, wrap, err := ExpandU16(expanded, raw)
		if err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if wrap {
			wrapsSeen++
		}
		// pion's rollover count is exactly the high bits of its state
		wantRollover := seq.RollOverCount()
		if got>>16 != wantRollover {
			t.Fatalf("step %d raw=%d: rollover %d want %d", i, raw, got>>16, wantRollover)
		}
		expanded = got
	}
	// 70000 forward steps from 65530 cross the 16-bit modulus more than once;
	// the wrap flag must fire exactly as often as pion's rollover counter.
	wantRollovers := seq.RollOverCount()
	if wrapsSeen != int(wantRollovers) || wantRollovers < 1 {
		t.Fatalf("wrap flags = %d, pion rollovers = %d", wrapsSeen, wantRollovers)
	}
}

func TestAdd64Overflow(t *testing.T) {
	if _, err := Add64(mathMaxInt64, 1); err != ErrOverflow {
		t.Fatalf("Add64 boundary err = %v, want ErrOverflow", err)
	}
	if v, err := Add64(40, 2); err != nil || v != 42 {
		t.Fatalf("Add64 normal case = %d, %v", v, err)
	}
}

func TestBuildTimelineVFRDriftAndWrap(t *testing.T) {
	// Continuous chain placed just below the 2^32 boundary: every forward
	// delta stays within the RTP dropout window, so the chain crosses the
	// edge via ordinary forward wraps rather than a giant jump.
	nearEdge := uint64(0xFFFFFFFF) - 40
	marks := []Mark{
		{Index: 0, Segment: "a.m4s", RawSeq: 65534, RawBaseTS: uint32(nearEdge), Timescale: 90000,
			SampleDurations: []uint32{300, 300, 150, 450}}, // VFR, sum 1200
		// expected raw base = nearEdge+1200 (wraps); actual is 5 ticks later
		{Index: 1, Segment: "b.m4s", RawSeq: 65535,
			RawBaseTS: uint32(nearEdge + 1205), Timescale: 90000,
			SampleDurations: []uint32{300, 300}},
		// sequence number wraps 65535 -> 0; base continues 600 ticks later
		{Index: 2, Segment: "c.m4s", RawSeq: 0,
			RawBaseTS: uint32(nearEdge + 1205 + 600), Timescale: 90000,
			SampleDurations: []uint32{300}},
	}
	tl, errs := Build(marks)
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if len(tl.Rows) != 3 {
		t.Fatalf("rows = %d", len(tl.Rows))
	}
	if !tl.Rows[0].VFR || tl.Rows[1].VFR {
		t.Fatal("VFR flag must be driven by distinct sample deltas")
	}
	if d := tl.Rows[0].DurationMs; d < 13.33 || d > 13.34 {
		t.Fatalf("VFR duration must come from summed deltas, got %f", d)
	}
	// only the injected 5-tick drift gap is a discontinuity; the boundary
	// crossings are modular forward steps and must not be counted as gaps
	if tl.Discontinuities != 1 {
		t.Fatalf("drift discontinuities = %d, want 1", tl.Discontinuities)
	}
	if !tl.Rows[2].Wrap || tl.Rows[2].Seq != mod16 {
		t.Fatalf("seq wrap not expanded: row=%+v", tl.Rows[2])
	}
	if tl.DriftPPM <= 0 {
		t.Fatalf("drift ppm must be positive, got %f", tl.DriftPPM)
	}
}

func TestExpandU32OverflowBoundary(t *testing.T) {
	// forward step past the int64 ceiling must be reported as overflow
	if _, _, err := ExpandU32(mathMaxInt64, 10); err != ErrOverflow {
		t.Fatalf("err = %v, want ErrOverflow", err)
	}
	// a backward modular step within range is a legal wrap
	next, wrap, err := ExpandU32(100, 90)
	if err != nil || !wrap || next != 90 {
		t.Fatalf("wrap step: next=%d wrap=%v err=%v", next, wrap, err)
	}
	// a backward wrap that would produce a negative expanded counter
	if _, _, err := ExpandU32(5, 0xFFFFFFF0); err != ErrOverflow {
		t.Fatalf("err = %v, want ErrOverflow", err)
	}
}

const mathMaxInt64 = uint64(1<<63 - 1)
