package worker

import (
	"testing"

	"mediatrace/internal/ingest"
	"mediatrace/internal/planner"
	"mediatrace/internal/rebuild"
)

func TestTaskFailureKeepsPositionAndContinues(t *testing.T) {
	st := &rebuild.State{}
	st.Points = []rebuild.TimelinePoint{
		{ItemID: 1, Source: ingest.SourceMXF, SourceOffset: 8, MediaNanos: 1000, InputBytes: 10},
		{ItemID: 2, Source: ingest.SourceMP4, SourceOffset: 40, MediaNanos: -5, InputBytes: 12},
		{ItemID: 3, Source: ingest.SourceMXF, SourceOffset: 60, MediaNanos: 2000, InputBytes: 14},
	}
	sel := planner.Candidate{Name: "compact", Quality: 1, DeliverBytes: planner.HeaderCompact + planner.EntryCompact*3}
	plan := planner.Plan{Feasible: true, Selected: &sel}

	res := Run(st, &plan, 2)
	if len(res.Entries) != 3 {
		t.Fatalf("all slots must be filled, got %d", len(res.Entries))
	}
	if len(res.Failed) != 1 || res.Failed[0].ItemID != 2 || res.Failed[0].Index != 1 {
		t.Fatalf("failure must be pinned to item 2 index 1, got %+v", res.Failed)
	}
	if res.Failed[0].Code != ingest.CodeTaskFailed {
		t.Fatalf("failure code = %q", res.Failed[0].Code)
	}
	if res.Entries[1].Status != ingest.CodeTaskFailed {
		t.Fatalf("entry status = %q", res.Entries[1].Status)
	}
	// Independent tasks still succeeded.
	if res.Entries[0].Status != ingest.CodeOK || res.Entries[2].Status != ingest.CodeOK {
		t.Fatal("sibling tasks must continue after a failure")
	}
}
