package validate

import (
	"testing"

	"mediatrace/internal/fixture"
	"mediatrace/internal/ingest"
	"mediatrace/internal/planner"
	"mediatrace/internal/rebuild"
	"mediatrace/internal/worker"
)

type assembled struct {
	st   *rebuild.State
	m    rebuild.Metrics
	plan *planner.Plan
	res  *worker.Result
	in   rebuild.Input
}

func assemble(t *testing.T, name string, budget int64, policy ingest.Source) assembled {
	t.Helper()
	b := fixture.Build(name)
	mxf, _ := ingest.ParseMXF(b.MXF)
	mp4, _ := ingest.ParseMP4(b.MP4)
	ev, _ := ingest.ParseEvents(b.Events)
	rt, _ := ingest.ParseRTP(b.RTP)
	in := rebuild.Input{MXF: mxf, MP4: mp4, Events: ev, RTP: rt, ColorPolicy: policy}
	st := rebuild.Build(in)
	m := rebuild.CountMetrics(in, st)
	plan := planner.Choose(planner.CandidatesFromState(st, m), budget, planner.DefaultGate())
	res := worker.Run(st, &plan, 4)
	return assembled{st: st, m: m, plan: &plan, res: res, in: in}
}

func TestNormalPassesValidation(t *testing.T) {
	a := assemble(t, "normal", 120, ingest.SourceMXF)
	rep := Check(a.st, a.m, a.plan, a.res)
	if !rep.Passed {
		t.Fatalf("expected pass, failures: %+v", rep.Failures)
	}
	if rep.ChecksRun < 6 {
		t.Fatalf("checks run = %d", rep.ChecksRun)
	}
}

func TestBoundaryWithoutPolicyRejected(t *testing.T) {
	a := assemble(t, "boundary", 120, "")
	rep := Check(a.st, a.m, a.plan, a.res)
	if rep.Passed {
		t.Fatal("color conflict without policy must reject")
	}
	found := false
	for _, f := range rep.Failures {
		if f.Code == ingest.CodeColorAmbiguous {
			found = true
		}
	}
	if !found {
		t.Fatalf("want COLOR_AMBIGUOUS, got %+v", rep.Failures)
	}
}

func TestBoundaryWithPolicyPasses(t *testing.T) {
	a := assemble(t, "boundary", 120, ingest.SourceMXF)
	rep := Check(a.st, a.m, a.plan, a.res)
	if !rep.Passed {
		t.Fatalf("explicit policy must pass: %+v", rep.Failures)
	}
}

func TestInfeasiblePlanRejected(t *testing.T) {
	a := assemble(t, "recovery", 10, ingest.SourceMXF)
	rep := Check(a.st, a.m, a.plan, a.res)
	if rep.Passed {
		t.Fatal("infeasible plan must reject")
	}
	found := false
	for _, f := range rep.Failures {
		if f.Code == ingest.CodeInfeasible {
			found = true
		}
	}
	if !found {
		t.Fatalf("want INFEASIBLE, got %+v", rep.Failures)
	}
}

func TestTamperedEntryCountRejected(t *testing.T) {
	a := assemble(t, "normal", 120, ingest.SourceMXF)
	tampered := *a.res
	tampered.Entries = tampered.Entries[:10] // drop two entries
	rep := Check(a.st, a.m, a.plan, &tampered)
	if rep.Passed {
		t.Fatal("mapping count tampering must be rejected")
	}
}

func TestTamperedBytesRejected(t *testing.T) {
	a := assemble(t, "normal", 120, ingest.SourceMXF)
	tampered := *a.res
	tampered.TotalOutputBytes += 7
	rep := Check(a.st, a.m, a.plan, &tampered)
	if rep.Passed {
		t.Fatal("byte drift must be rejected")
	}
	var found bool
	for _, f := range rep.Failures {
		if f.Position == "bytes" && f.Deviation == 7 {
			found = true
		}
	}
	if !found {
		t.Fatalf("want byte failure with deviation 7, got %+v", rep.Failures)
	}
}

func TestTamperedTimeRejected(t *testing.T) {
	a := assemble(t, "normal", 120, ingest.SourceMXF)
	tampered := *a.res
	tampered.Entries = append([]worker.Entry(nil), a.res.Entries...)
	tampered.Entries[3].MediaNanos += 99
	rep := Check(a.st, a.m, a.plan, &tampered)
	if rep.Passed {
		t.Fatal("time drift must be rejected")
	}
}

func TestBudgetOverrunRejected(t *testing.T) {
	a := assemble(t, "normal", 120, ingest.SourceMXF)
	tampered := *a.res
	tampered.TotalOutputBytes = a.plan.Budget + 1
	rep := Check(a.st, a.m, a.plan, &tampered)
	var found bool
	for _, f := range rep.Failures {
		if f.Position == "budget" {
			found = true
		}
	}
	if !found {
		t.Fatalf("want budget failure, got %+v", rep.Failures)
	}
}

func TestDamagedStreamStillValidatesAfterRecovery(t *testing.T) {
	a := assemble(t, "damaged", 120, ingest.SourceMXF)
	if len(a.st.Damage) == 0 {
		t.Fatal("damaged fixture must carry damage records")
	}
	rep := Check(a.st, a.m, a.plan, a.res)
	if !rep.Passed {
		t.Fatalf("recovered damaged stream should validate: %+v", rep.Failures)
	}
}
