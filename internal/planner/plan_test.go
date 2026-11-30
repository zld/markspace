package planner

import (
	"testing"

	"mediatrace/internal/fixture"
	"mediatrace/internal/ingest"
	"mediatrace/internal/rebuild"
)

func rebuildState(t *testing.T, name string, policy ingest.Source) (*rebuild.State, rebuild.Metrics) {
	t.Helper()
	b := fixture.Build(name)
	mxf, _ := ingest.ParseMXF(b.MXF)
	mp4, _ := ingest.ParseMP4(b.MP4)
	ev, _ := ingest.ParseEvents(b.Events)
	rt, _ := ingest.ParseRTP(b.RTP)
	in := rebuild.Input{MXF: mxf, MP4: mp4, Events: ev, RTP: rt, ColorPolicy: policy}
	st := rebuild.Build(in)
	m := rebuild.CountMetrics(in, st)
	return st, m
}

func TestChoosePrefersFewestBytesAmongQualified(t *testing.T) {
	cands := []Candidate{
		{Name: "full", Quality: 1, DeliverBytes: 300},
		{Name: "compact", Quality: 0.9, DeliverBytes: 100},
		{Name: "balanced", Quality: 0.95, DeliverBytes: 200},
	}
	plan := Choose(cands, 500, DefaultGate())
	if !plan.Feasible || plan.Selected.Name != "compact" {
		t.Fatalf("want compact, got %+v", plan)
	}
}

func TestBudgetIsHardLimit(t *testing.T) {
	cands := []Candidate{
		{Name: "a", Quality: 1, DeliverBytes: 100},
		{Name: "b", Quality: 1, DeliverBytes: 200},
	}
	plan := Choose(cands, 150, DefaultGate())
	if !plan.Feasible || plan.Selected.Name != "a" {
		t.Fatalf("budget must exclude b, got %+v", plan)
	}
	infeasible := Choose(cands, 50, DefaultGate())
	if infeasible.Feasible || infeasible.RejectCode != "INFEASIBLE" {
		t.Fatalf("want infeasible plan, got %+v", infeasible)
	}
}

func TestQualityGateBlocksLowQuality(t *testing.T) {
	cands := []Candidate{
		{Name: "cheap", Quality: 0.2, DeliverBytes: 10},
		{Name: "ok", Quality: 0.85, DeliverBytes: 20},
	}
	plan := Choose(cands, 500, DefaultGate())
	if !plan.Feasible || plan.Selected.Name != "ok" {
		t.Fatalf("low-quality candidate must be gated out, got %+v", plan)
	}
}

func TestLatenessGate(t *testing.T) {
	cands := []Candidate{
		{Name: "late", Quality: 1, WorstLate: 20_000_000, DeliverBytes: 10},
	}
	plan := Choose(cands, 500, DefaultGate())
	if plan.Feasible {
		t.Fatal("candidate exceeding lateness gate must be rejected")
	}
}

func TestDeterministicTieBreak(t *testing.T) {
	cands := []Candidate{
		{Name: "zeta", Quality: 1, DeliverBytes: 100},
		{Name: "alpha", Quality: 1, DeliverBytes: 100},
	}
	p1 := Choose(cands, 500, DefaultGate())
	p2 := Choose(cands, 500, DefaultGate())
	if p1.Selected.Name != "alpha" || p2.Selected.Name != "alpha" {
		t.Fatalf("tie-break not deterministic: %s %s", p1.Selected.Name, p2.Selected.Name)
	}
}

func TestCandidatesFromNormalState(t *testing.T) {
	st, m := rebuildState(t, "normal", ingest.SourceMXF)
	cands := CandidatesFromState(st, m)
	if len(cands) != 3 {
		t.Fatalf("want 3 candidates, got %d", len(cands))
	}
	// All 12 items have events in the normal fixture => coverage 1.0.
	for _, c := range cands {
		if c.Quality < 0.8 {
			t.Fatalf("candidate %s below gate: %f", c.Name, c.Quality)
		}
	}
	plan := Choose(cands, 120, DefaultGate())
	if !plan.Feasible {
		t.Fatalf("normal fixture must be feasible at budget 120, got %s", plan.RejectReason)
	}
}

func TestRecoveryBudgetScenario(t *testing.T) {
	st, m := rebuildState(t, "recovery", ingest.SourceMXF)
	cands := CandidatesFromState(st, m)
	// Small budget rejects every profile; a larger one admits the compact.
	small := Choose(cands, 10, DefaultGate())
	if small.Feasible {
		t.Fatal("small budget must be infeasible")
	}
	large := Choose(cands, cands[len(cands)-1].DeliverBytes, DefaultGate())
	if !large.Feasible {
		t.Fatal("raised budget must make the plan feasible")
	}
}
