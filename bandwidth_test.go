package archive

import (
	"strings"
	"testing"
)

func TestSlidingWindowAverage(t *testing.T) {
	samples := []BandwidthSample{
		{TimeNs: 0, BytesPerS: 100},
		{TimeNs: 500_000_000, BytesPerS: 300},
		{TimeNs: 2_000_000_000, BytesPerS: 900},
	}
	w := SlidingWindow{WidthNs: 1_000_000_000}
	got, ok := w.Estimate(samples, 600_000_000)
	if !ok || got != 200 {
		t.Fatalf("got %d ok=%v want 200", got, ok)
	}
	if _, ok := w.Estimate(samples, -5_000_000_000); ok {
		t.Fatal("no sample should be in window")
	}
}

func TestPlanBudgetDeterministic(t *testing.T) {
	reqs := []BudgetRequest{
		{Interval: Interval{0, 100}, Bytes: 10, Seq: 0},
		{Interval: Interval{100, 200}, Bytes: 10, Seq: 1},
		{Interval: Interval{200, 300}, Bytes: 10, Seq: 2},
	}
	// A link fast enough that only the configured budget binds.
	samples := []BandwidthSample{{TimeNs: 0, BytesPerS: 1_000_000_000}}
	w := SlidingWindow{WidthNs: 1_000_000_000}
	a := PlanBudget(reqs, 15, samples, w, "media")
	b := PlanBudget(reqs, 15, samples, w, "media")
	if len(a.Decisions) != len(b.Decisions) {
		t.Fatal("decision count differs between identical runs")
	}
	for i := range a.Decisions {
		if a.Decisions[i] != b.Decisions[i] {
			t.Fatalf("decision %d differs: %+v vs %+v", i, a.Decisions[i], b.Decisions[i])
		}
	}
	if a.SpentBytes != 10 {
		t.Fatalf("spent=%d want 10", a.SpentBytes)
	}
	if len(a.Deferred) != 1 {
		t.Fatalf("deferred=%v", a.Deferred)
	}
	if a.NeededBytes != 30 {
		t.Fatalf("needed=%d", a.NeededBytes)
	}
}

func TestPlanBudgetBandwidthIsTheSecondLimit(t *testing.T) {
	// With a slow link the first interval is deferred even though the budget
	// is ample, and the shortfall is recorded.
	reqs := []BudgetRequest{{Interval: Interval{0, 1_000_000_000}, Bytes: 10, Seq: 0}}
	samples := []BandwidthSample{{TimeNs: 0, BytesPerS: 1}}
	plan := PlanBudget(reqs, 1000, samples, SlidingWindow{WidthNs: 1_000_000_000}, "media")
	if plan.SpentBytes != 0 || len(plan.Deferred) != 1 {
		t.Fatalf("slow link admitted bytes: %+v", plan)
	}
	if len(plan.Anomalies) != 1 || !strings.Contains(plan.Anomalies[0].Actual, "shortfall") {
		t.Fatalf("shortfall not recorded: %v", plan.Anomalies)
	}
}

func TestPlanBudgetNeverExceedsBudget(t *testing.T) {
	var reqs []BudgetRequest
	for i := 0; i < 100; i++ {
		reqs = append(reqs, BudgetRequest{Interval: Interval{int64(i) * 1_000_000_000, int64(i+1) * 1_000_000_000}, Bytes: 64, Seq: i})
	}
	// Huge bandwidth: the planner may refill, but must never spend above the
	// budget ceiling.
	samples := []BandwidthSample{{TimeNs: 0, BytesPerS: 1 << 40}}
	plan := PlanBudget(reqs, 512, samples, SlidingWindow{WidthNs: 1_000_000_000}, "media")
	if plan.SpentBytes > 512 {
		t.Fatalf("spent %d over budget", plan.SpentBytes)
	}
}

func TestPlanBudgetShrinksWhenBandwidthFalls(t *testing.T) {
	// High bandwidth early, none later: the later intervals are deferred.
	var reqs []BudgetRequest
	for i := 0; i < 6; i++ {
		reqs = append(reqs, BudgetRequest{Interval: Interval{int64(i) * 1_000_000_000, int64(i+1) * 1_000_000_000}, Bytes: 200, Seq: i})
	}
	samples := []BandwidthSample{
		{TimeNs: 0, BytesPerS: 1000},
		{TimeNs: 1_000_000_000, BytesPerS: 1000},
		{TimeNs: 5_000_000_000, BytesPerS: 1},
	}
	w := SlidingWindow{WidthNs: 2_000_000_000}
	plan := PlanBudget(reqs, 300, samples, w, "media")
	if len(plan.Deferred) == 0 {
		t.Fatal("expected deferrals as bandwidth falls")
	}
	for _, d := range plan.Decisions {
		if !d.Allowed && d.Rate > 0 && d.Need <= d.After {
			t.Fatalf("interval with room was deferred: %+v", d)
		}
	}
}
