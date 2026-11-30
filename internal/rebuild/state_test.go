package rebuild

import (
	"testing"

	"mediatrace/internal/fixture"
	"mediatrace/internal/ingest"
)

func parseBundle(t *testing.T, b *fixture.Bundle) Input {
	t.Helper()
	mxf, err := ingest.ParseMXF(b.MXF)
	if err != nil {
		t.Fatal(err)
	}
	mp4, err := ingest.ParseMP4(b.MP4)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := ingest.ParseEvents(b.Events)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := ingest.ParseRTP(b.RTP)
	if err != nil {
		t.Fatal(err)
	}
	return Input{MXF: mxf, MP4: mp4, Events: ev, RTP: rt}
}

func TestBuildNormalTimeline(t *testing.T) {
	b := fixture.Build("normal")
	in := parseBundle(t, b)
	st := Build(in)
	if len(st.Points) != 12 {
		t.Fatalf("points = %d want 12", len(st.Points))
	}
	// Points must be re-sequenced by media time even though sources differ.
	for i := 1; i < len(st.Points); i++ {
		if st.Points[i].MediaNanos < st.Points[i-1].MediaNanos {
			t.Fatalf("points not sorted at %d: %d < %d", i,
				st.Points[i].MediaNanos, st.Points[i-1].MediaNanos)
		}
	}
	m := CountMetrics(in, st)
	if m.Missing != 1 {
		t.Fatalf("missing = %d want 1", m.Missing)
	}
	if m.Duplicates != 2 {
		t.Fatalf("duplicates = %d want 2", m.Duplicates)
	}
	// Every point must retain a source offset.
	for _, pt := range st.Points {
		if pt.SourceOffset <= 0 {
			t.Fatalf("item %d missing source offset", pt.ItemID)
		}
	}
	// MXF item 1: 1000 ticks at 48kHz = 20833333 ns (rounded).
	if st.Points[0].MediaNanos != 20833333 {
		t.Fatalf("first media nanos = %d want 20833333", st.Points[0].MediaNanos)
	}
}

func TestLateNanosAndUnifiedClock(t *testing.T) {
	b := fixture.Build("normal")
	in := parseBundle(t, b)
	st := Build(in)
	m := CountMetrics(in, st)
	// Item 3's event arrived after item 4's, but per-item late values must
	// still be computed against that item's own media time.
	var item3 *TimelinePoint
	for i := range st.Points {
		if st.Points[i].ItemID == 3 {
			item3 = &st.Points[i]
		}
	}
	if item3 == nil || !item3.HasEvent {
		t.Fatal("item 3 event missing after rebuild")
	}
	if item3.LateNanos != item3.EventNanos-item3.MediaNanos {
		t.Fatalf("late delta inconsistent: %+v", item3)
	}
	// Arrival jitter must produce distinct, positive late values; the
	// out-of-order item 3 carries the largest lateness.
	if m.MaxLateNanos <= 0 {
		t.Fatalf("expected positive max lateness, got %d", m.MaxLateNanos)
	}
	if item3.LateNanos != m.MaxLateNanos {
		t.Fatalf("item 3 late %d should be max %d", item3.LateNanos, m.MaxLateNanos)
	}
	distinct := map[int64]bool{}
	for _, pt := range st.Points {
		if pt.HasEvent {
			distinct[pt.LateNanos] = true
		}
	}
	if len(distinct) < 2 {
		t.Fatalf("late values should vary across items, got %d distinct", len(distinct))
	}
}

func TestColorConflictRequiresPolicy(t *testing.T) {
	b := fixture.Build("boundary")
	in := parseBundle(t, b)
	st := Build(in) // no policy
	if !st.Color.Ambiguous {
		t.Fatal("conflict without policy must be ambiguous")
	}
	if len(st.Color.Sources) != 2 {
		t.Fatalf("both color sources must be retained, got %d", len(st.Color.Sources))
	}
	in.ColorPolicy = ingest.SourceMXF
	st2 := Build(in)
	if st2.Color.Ambiguous || st2.Color.Chosen != ingest.SourceMXF {
		t.Fatalf("mxf policy must resolve conflict, got %+v", st2.Color)
	}
}

func TestColorConsistentNoAmbiguity(t *testing.T) {
	b := fixture.Build("normal")
	in := parseBundle(t, b)
	st := Build(in)
	if st.Color.Ambiguous {
		t.Fatal("consistent color must not be ambiguous")
	}
}

func TestDamageAggregatedWithOffsets(t *testing.T) {
	b := fixture.Build("damaged")
	in := parseBundle(t, b)
	st := Build(in)
	if len(st.Damage) == 0 {
		t.Fatal("damaged fixture must aggregate damage")
	}
	streams := map[string]bool{}
	for _, d := range st.Damage {
		if d.Code == "" || d.Offset < 0 {
			t.Fatalf("damage missing code/offset: %+v", d)
		}
		streams[d.Stream] = true
	}
	if len(streams) < 2 {
		t.Fatalf("expected damage in multiple streams, got %v", streams)
	}
	// Logical timeline must still contain all 12 items after recovery.
	if len(st.Points) != 12 {
		t.Fatalf("points after recovery = %d want 12", len(st.Points))
	}
}

func TestDeterministicRebuild(t *testing.T) {
	b := fixture.Build("normal")
	in := parseBundle(t, b)
	st1 := Build(in)
	st2 := Build(in)
	if len(st1.Points) != len(st2.Points) {
		t.Fatal("rebuild length differs across runs")
	}
	for i := range st1.Points {
		if st1.Points[i] != st2.Points[i] {
			t.Fatalf("point %d differs across runs", i)
		}
	}
}

func TestOutOfOrderCount(t *testing.T) {
	b := fixture.Build("normal")
	in := parseBundle(t, b)
	if got := OutOfOrderCount(in.RTP); got == 0 {
		t.Fatal("fixture contains a deliberate reordering")
	}
}
