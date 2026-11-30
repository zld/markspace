package timeline

import (
	"testing"

	"github.com/pion/rtp"

	"mediasync/model"
)

func pkt(seq uint16, ts uint32) *rtp.Packet {
	return &rtp.Packet{Header: rtp.Header{SequenceNumber: seq, Timestamp: ts}, Payload: []byte{0xAA}}
}

func TestClockBasicMapping(t *testing.T) {
	c := NewClock(ClockConfig{ClockRate: 1000, SegmentSource: "seg0.m4s"})
	ev0, err := c.Process(pkt(0, 0), 0)
	if err != nil {
		t.Fatal(err)
	}
	if ev0.Unified != 0 {
		t.Fatalf("first event not anchored at 0, got %d", ev0.Unified)
	}
	ev1, err := c.Process(pkt(1, 1), 1)
	if err != nil {
		t.Fatal(err)
	}
	// 1 tick at 1000Hz = 1e6 ns.
	if ev1.Unified != Unit(1_000_000) {
		t.Fatalf("unified = %d, want 1000000", ev1.Unified)
	}
	if ev1.RawTimestamp != 1 || ev1.Sequence != 1 {
		t.Fatal("raw timestamp/sequence not preserved")
	}
}

func TestClockWrapExpansion(t *testing.T) {
	// 16-bit modular span so a wrap is easy to construct.
	c := NewClock(ClockConfig{ClockRate: 1000, WrapSpan: 1 << 16, MaxJump: 1000, SegmentSource: "seg"})
	if _, err := c.Process(pkt(10, 65530), 0); err != nil {
		t.Fatal(err)
	}
	ev, err := c.Process(pkt(11, 5), 1) // wrapped forward by 11 ticks
	if err != nil {
		t.Fatalf("wrap rejected after continuity: %v", err)
	}
	if ev.ExtendedTS != 65541 {
		t.Fatalf("extended = %d, want 65541", ev.ExtendedTS)
	}
	if ev.RawTimestamp != 5 {
		t.Fatal("raw timestamp not preserved across wrap")
	}
}

func TestClockDiscontinuity(t *testing.T) {
	c := NewClock(ClockConfig{ClockRate: 1000, WrapSpan: 1 << 16, MaxJump: 100, SegmentSource: "seg"})
	if _, err := c.Process(pkt(0, 0), 0); err != nil {
		t.Fatal(err)
	}
	_, err := c.Process(pkt(1, 5000), 1)
	me := model.AsMediaError(err)
	if me == nil || me.Category != model.CatDiscontinuity {
		t.Fatalf("want discontinuity error, got %v", err)
	}
	if me.Sample != 1 {
		t.Fatalf("sample not annotated: %+v", me)
	}
}

func TestWatermarkOrderingAndLate(t *testing.T) {
	w := NewWatermark(100)
	events := []*PacketEvent{
		{Sequence: 0, Unified: 1000, SampleIndex: 0},
		{Sequence: 1, Unified: 1050, SampleIndex: 1}, // out of order
		{Sequence: 2, Unified: 1020, SampleIndex: 2},
	}
	for _, ev := range events {
		if err := w.Observe(ev); err != nil {
			t.Fatal(err)
		}
	}
	// mark=1050, window=100: events at <=950 would be drained, so the events
	// around 1000 are still inside the window. Widen the mark first by
	// observing a later event, then all earlier ones become deliverable.
	if err := w.Observe(&PacketEvent{Sequence: 3, Unified: 1200, SampleIndex: 3}); err != nil {
		t.Fatal(err)
	}
	ready := w.Drain() // limit=1100: first three events are now safe
	if len(ready) != 3 || ready[0].Unified != 1000 || ready[1].Unified != 1020 {
		t.Fatalf("drain order wrong: %+v", ready)
	}
	// Mark is 1200, so the safe boundary is 1100: an event at 1150 is still
	// inside the reorder window and must be accepted.
	if err := w.Observe(&PacketEvent{Sequence: 4, Unified: 1150, SampleIndex: 4}); err != nil {
		t.Fatal("event inside window should be accepted")
	}
	// An event older than mark-window=1100 is late.
	late := &PacketEvent{Sequence: 9, Unified: 800, SampleIndex: 9}
	err := w.Observe(late)
	if me := model.AsMediaError(err); me == nil || me.Category != model.CatLateEvent {
		t.Fatalf("want late event error, got %v", err)
	}
}

func TestReplayPlanNearestCheckpoint(t *testing.T) {
	log := NewEventLog()
	for i := 0; i < 30; i++ {
		log.Append(i/10, int64(i), Unit(i*1000), []byte{byte(i)})
	}
	cps := []Checkpoint{
		{SegmentIndex: 0, EventIndex: 0, Unified: 0},
		{SegmentIndex: 1, EventIndex: 10, Unified: 10000},
		{SegmentIndex: 2, EventIndex: 20, Unified: 20000},
	}
	plan := log.PlanReplay(25, 24500, 2, cps)
	if plan.SegmentIndex != 1 || plan.FromEvent != 10 || plan.Unified != 10000 {
		t.Fatalf("nearest completed segment before late one not selected: %+v", plan)
	}
	sliced := log.Slice(plan.FromEvent)
	if len(sliced) != 20 || sliced[0].SampleIndex != 10 {
		t.Fatalf("replay slice wrong: len=%d first=%d", len(sliced), sliced[0].SampleIndex)
	}
	// A late event in segment 0 must fall back to the origin.
	plan = log.PlanReplay(5, 4500, 0, cps)
	if plan.SegmentIndex != 0 || plan.FromEvent != 0 {
		t.Fatalf("early replay should restart at origin: %+v", plan)
	}
	// Without a segment hint the time-ordered fallback still works.
	plan = log.PlanReplay(25, 24500, -1, cps)
	if plan.SegmentIndex != 2 || plan.FromEvent != 20 {
		t.Fatalf("time-ordered fallback wrong: %+v", plan)
	}
}
