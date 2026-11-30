package config_test

import (
	"testing"

	"avpipe/internal/config"
	"avpipe/internal/fixture"
	"avpipe/internal/repair"
	"avpipe/internal/scan"
)

func load(t *testing.T) (*scan.Index, *repair.Report) {
	t.Helper()
	dir := t.TempDir()
	if _, err := fixture.Generate(fixture.Options{Case: fixture.CaseNormal, Out: dir}); err != nil {
		t.Fatal(err)
	}
	idx, err := scan.Load(scan.Options{InputDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return idx, repair.Repair(idx)
}

func TestDeriveRespectsEveryLimit(t *testing.T) {
	idx, rep := load(t)
	for _, lim := range []config.Limits{
		{TargetCoverage: 0.5, MaxKbps: 900, BudgetMS: 80},
		{TargetCoverage: 0.75, MaxKbps: 300, BudgetMS: 80},
		{TargetCoverage: 0.75, MaxKbps: 900, BudgetMS: 5},
	} {
		cfg := config.Derive(idx, rep, lim, config.Measure(idx, rep, 0))
		if !cfg.Feasible {
			t.Fatalf("limits %+v unexpectedly infeasible: %s", lim, cfg.InfeasibleReason)
		}
		if cfg.Kbps > lim.MaxKbps {
			t.Fatalf("kbps %d > limit %d", cfg.Kbps, lim.MaxKbps)
		}
		if cfg.BudgetMS > lim.BudgetMS {
			t.Fatalf("budget %d > limit %d", cfg.BudgetMS, lim.BudgetMS)
		}
		if cfg.Coverage > lim.TargetCoverage {
			t.Fatalf("coverage %.4f > target %.4f", cfg.Coverage, lim.TargetCoverage)
		}
	}
}

func TestDeriveIsDeterministic(t *testing.T) {
	idx, rep := load(t)
	lim := config.Limits{TargetCoverage: 0.75, MaxKbps: 900, BudgetMS: 80}
	a := config.Derive(idx, rep, lim, config.Measure(idx, rep, 0))
	b := config.Derive(idx, rep, lim, config.Measure(idx, rep, 0))
	if a.Digest() != b.Digest() {
		t.Fatalf("derived config digest is not deterministic")
	}
}

func TestDeriveRejectsImpossibleConstraints(t *testing.T) {
	idx, rep := load(t)
	lim := config.Limits{TargetCoverage: 0.99, MaxKbps: 1, BudgetMS: 80}
	cfg := config.Derive(idx, rep, lim, config.Measure(idx, rep, 0))
	if cfg.Feasible || cfg.InfeasibleReason == "" {
		t.Fatalf("expected infeasible with reason, got feasible=%t reason=%q", cfg.Feasible, cfg.InfeasibleReason)
	}
}

func TestDeriveRejectsInvalidLimits(t *testing.T) {
	idx, rep := load(t)
	for _, lim := range []config.Limits{
		{TargetCoverage: 0, MaxKbps: 900, BudgetMS: 80},
		{TargetCoverage: 1.5, MaxKbps: 900, BudgetMS: 80},
		{TargetCoverage: 0.75, MaxKbps: 0, BudgetMS: 80},
		{TargetCoverage: 0.75, MaxKbps: 900, BudgetMS: 0},
	} {
		cfg := config.Derive(idx, rep, lim, config.Measure(idx, rep, 0))
		if cfg.Feasible {
			t.Fatalf("limits %+v accepted", lim)
		}
	}
}

func TestAllocationsSumToBitrate(t *testing.T) {
	idx, rep := load(t)
	lim := config.Limits{TargetCoverage: 0.75, MaxKbps: 900, BudgetMS: 80}
	cfg := config.Derive(idx, rep, lim, config.Measure(idx, rep, 0))
	sum := 0
	for _, a := range cfg.Allocations {
		if a.Track <= 0 || a.Kbps < 0 || a.Reason == "" {
			t.Fatalf("bad allocation %+v", a)
		}
		sum += a.Kbps
	}
	if sum != cfg.Kbps {
		t.Fatalf("allocations %d != kbps %d", sum, cfg.Kbps)
	}
}
