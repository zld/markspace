package archive

import (
	"fmt"
	"sort"
)

// BandwidthSample is one measurement of available throughput. TimeNs is when
// the sample was taken, on the same clock as PTS-derived intervals.
type BandwidthSample struct {
	TimeNs    int64
	BytesPerS int64
}

// BudgetPlan is the deterministic outcome of planning a recovery run against
// a byte budget that follows a sliding-window bandwidth estimate.
type BudgetPlan struct {
	BudgetBytes int64
	// NeededBytes is the cost of every validated interval before budgeting;
	// SpentBytes is what was admitted.
	NeededBytes int64
	SpentBytes  int64
	Deferred    []Interval
	Anomalies   []AnomalyError
	Decisions   []BudgetDecision
}

// BudgetDecision is one interval's admission outcome.
type BudgetDecision struct {
	Interval Interval `json:"interval"`
	Need     int64    `json:"need_bytes"`
	Rate     int64    `json:"estimate_bytes_per_s"`
	Allowed  bool     `json:"allowed"`
	After    int64    `json:"remaining_bytes"`
}

// SlidingWindow keeps the samples inside a trailing time window and returns the
// mean bytes/second. It returns ok=false when no sample applies.
type SlidingWindow struct {
	WidthNs int64
}

func (w SlidingWindow) Estimate(samples []BandwidthSample, at int64) (int64, bool) {
	if len(samples) == 0 {
		return 0, false
	}
	if w.WidthNs <= 0 {
		w.WidthNs = int64(1_000_000_000)
	}
	lo := at - w.WidthNs
	var sum int64
	var n int64
	for _, s := range samples {
		if s.TimeNs <= at && s.TimeNs >= lo && s.BytesPerS > 0 {
			sum += s.BytesPerS
			n++
		}
	}
	if n == 0 {
		return 0, false
	}
	return sum / n, true
}

// BudgetRequest is one restore candidate: an interval and the bytes that
// copying its validated blocks would cost.
type BudgetRequest struct {
	Interval Interval
	Bytes    int64
	Seq      int
}

// PlanBudget walks requests in time order and admits those that fit in the
// remaining byte budget. At each interval it samples the sliding-window
// bandwidth estimate and credits the bytes that link could have delivered
// since the previous decision, capped at the configured budget. A falling
// estimate therefore shrinks future allowance without any state beyond the
// samples, and deferrals record the exact shortfall. The computation is pure
// integer arithmetic so reruns produce identical decisions.
func PlanBudget(requests []BudgetRequest, budget int64, samples []BandwidthSample, window SlidingWindow, part string) BudgetPlan {
	plan := BudgetPlan{BudgetBytes: budget}
	if budget < 0 {
		budget = 0
	}
	remaining := budget
	sorted := append([]BudgetRequest(nil), requests...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Interval.Start != sorted[j].Interval.Start {
			return sorted[i].Interval.Start < sorted[j].Interval.Start
		}
		return sorted[i].Seq < sorted[j].Seq
	})
	// credit accumulates bytes*ns of bandwidth allowance so integer
	// arithmetic never loses the sub-byte remainder. The budget is a ceiling:
	// the window can restore allowance spent earlier, but never raise the
	// total above the configured budget.
	var credit int64
	var prevAt int64
	havePrev := false
	for _, r := range sorted {
		plan.NeededBytes += r.Bytes
		rate, _ := window.Estimate(samples, r.Interval.Start)
		if havePrev && r.Interval.Start > prevAt && rate > 0 {
			elapsed := r.Interval.Start - prevAt
			if elapsed > 0 && rate <= (1<<62)/elapsed {
				credit += rate * elapsed
				if whole := credit / 1_000_000_000; whole > 0 {
					credit -= whole * 1_000_000_000
					remaining += whole
					if remaining > budget {
						remaining = budget
					}
				}
			}
		}
		prevAt = r.Interval.Start
		havePrev = true
		d := BudgetDecision{Interval: r.Interval, Need: r.Bytes, Rate: rate, After: remaining}
		if r.Bytes <= remaining {
			remaining -= r.Bytes
			plan.SpentBytes += r.Bytes
			d.Allowed = true
			d.After = remaining
			plan.Decisions = append(plan.Decisions, d)
			continue
		}
		d.Allowed = false
		d.After = remaining
		plan.Decisions = append(plan.Decisions, d)
		plan.Deferred = append(plan.Deferred, r.Interval)
		a := newAnomaly(CodeBudgetDeferred, StageRestore, part, -1, "budget")
		a.Interval = r.Interval
		a.Expected = fmt.Sprintf("budget>=%d", r.Bytes)
		a.Actual = fmt.Sprintf("remaining=%d shortfall=%d", remaining, r.Bytes-remaining)
		a.Message = "recovery interval deferred by byte budget"
		a.Recoverable = true
		plan.Anomalies = append(plan.Anomalies, a)
	}
	plan.Deferred = MergeIntervalsTouching(plan.Deferred)
	SortAnomalies(plan.Anomalies)
	return plan
}
