package worker

import (
	"testing"

	"mediatrace/internal/fixture"
	"mediatrace/internal/ingest"
	"mediatrace/internal/planner"
	"mediatrace/internal/rebuild"
)

func normalPlan(t *testing.T, budget int64) (*rebuild.State, *planner.Plan, rebuild.Metrics) {
	t.Helper()
	b := fixture.Build("normal")
	mxf, _ := ingest.ParseMXF(b.MXF)
	mp4, _ := ingest.ParseMP4(b.MP4)
	ev, _ := ingest.ParseEvents(b.Events)
	rt, _ := ingest.ParseRTP(b.RTP)
	in := rebuild.Input{MXF: mxf, MP4: mp4, Events: ev, RTP: rt, ColorPolicy: ingest.SourceMXF}
	st := rebuild.Build(in)
	m := rebuild.CountMetrics(in, st)
	plan := planner.Choose(planner.CandidatesFromState(st, m), budget, planner.DefaultGate())
	return st, &plan, m
}

func TestRunProducesCompleteMapping(t *testing.T) {
	st, plan, _ := normalPlan(t, 120)
	if !plan.Feasible {
		t.Fatalf("plan should be feasible: %s", plan.RejectReason)
	}
	res := Run(st, plan, 4)
	if len(res.Entries) != 12 {
		t.Fatalf("entries = %d want 12", len(res.Entries))
	}
	if len(res.Failed) != 0 {
		t.Fatalf("unexpected failures: %+v", res.Failed)
	}
	// Entries stay in timeline order and carry source offsets.
	for i, e := range res.Entries {
		if e.SourceOffset <= 0 || e.Status != ingest.CodeOK {
			t.Fatalf("entry %d bad: %+v", i, e)
		}
		if i > 0 && e.MediaNanos < res.Entries[i-1].MediaNanos {
			t.Fatal("entries not in timeline order")
		}
	}
	// Output bytes must equal the planner's selected candidate cost.
	if res.TotalOutputBytes != plan.Selected.DeliverBytes {
		t.Fatalf("output %d != planned %d", res.TotalOutputBytes, plan.Selected.DeliverBytes)
	}
}

func TestDeterministicAcrossWorkerCounts(t *testing.T) {
	st, plan, _ := normalPlan(t, 120)
	var first *Result
	for _, w := range []int{1, 2, 4, 8, 32} {
		res := Run(st, plan, w)
		if first == nil {
			first = res
			continue
		}
		if len(res.Entries) != len(first.Entries) {
			t.Fatalf("worker count %d changed entry count", w)
		}
		for i := range first.Entries {
			if res.Entries[i] != first.Entries[i] {
				t.Fatalf("worker count %d changed entry %d: %+v vs %+v",
					w, i, res.Entries[i], first.Entries[i])
			}
		}
		if res.TotalOutputBytes != first.TotalOutputBytes {
			t.Fatalf("worker count %d changed output bytes", w)
		}
	}
}

func TestRunRepeatedIsIdentical(t *testing.T) {
	st, plan, _ := normalPlan(t, 120)
	r1 := Run(st, plan, 4)
	r2 := Run(st, plan, 4)
	for i := range r1.Entries {
		if r1.Entries[i] != r2.Entries[i] {
			t.Fatalf("repeat run differs at %d", i)
		}
	}
}

func TestRunInfeasiblePlanProducesNothing(t *testing.T) {
	st, _, _ := normalPlan(t, 120)
	bad := planner.Plan{Feasible: false}
	res := Run(st, &bad, 4)
	if len(res.Entries) != 0 || res.Profile != "none" {
		t.Fatalf("infeasible plan must not produce entries: %+v", res)
	}
}

func TestWorkersClamped(t *testing.T) {
	st, plan, _ := normalPlan(t, 120)
	if res := Run(st, plan, 0); len(res.Entries) != 12 {
		t.Fatal("zero workers should clamp to 1")
	}
	if res := Run(st, plan, 10_000); len(res.Entries) != 12 {
		t.Fatal("huge worker count should clamp to MaxWorkers and still work")
	}
}
