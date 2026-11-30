package archive

import (
	"fmt"
	"math"
	"sort"
)

// BandwidthSample is one measurement of available throughput. TimeNs is when
// the sample was taken, on the same clock as the media intervals.
type BandwidthSample struct {
	TimeNs    int64
	BytesPerS int64
}

// BudgetPlan is the deterministic outcome of planning a recovery run against a
// byte budget that follows a sliding-window bandwidth estimate.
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

// BudgetDecision is one interval's admission outcome. Available is the
// allowance in force when the decision was made.
type BudgetDecision struct {
	Interval  Interval `json:"interval"`
	Need      int64    `json:"need_bytes"`
	Rate      int64    `json:"estimate_bytes_per_s"`
	Available int64    `json:"available_bytes"`
	Allowed   bool     `json:"allowed"`
	After     int64    `json:"remaining_bytes"`
}

// SlidingWindow keeps the samples inside a trailing time window and returns the
// mean bytes/second. It returns ok=false when no sample applies.
type SlidingWindow struct {
	WidthNs int64
}

func (w SlidingWindow) width() int64 {
	if w.WidthNs <= 0 {
		return int64(8 * 1_000_000_000)
	}
	return w.WidthNs
}

func (w SlidingWindow) Estimate(samples []BandwidthSample, at int64) (int64, bool) {
	if len(samples) == 0 {
		return 0, false
	}
	lo := at - w.width()
	var sum int64
	var n int64
	for _, s := range samples {
		if s.TimeNs <= at && s.TimeNs >= lo && s.BytesPerS > 0 {
			sum = satAdd(sum, s.BytesPerS)
			n++
		}
	}
	if n == 0 {
		return 0, false
	}
	return sum / n, true
}

// Capacity projects how many bytes the link can move during one full window at
// the current estimate. It is the sliding-window allowance for an interval.
func (w SlidingWindow) Capacity(samples []BandwidthSample, at int64) (int64, bool) {
	rate, ok := w.Estimate(samples, at)
	if !ok {
		return 0, false
	}
	return satMul(rate, w.width()/int64(1_000_000_000)), true
}

// BudgetRequest is one restore candidate: an interval and the bytes that
// copying its validated blocks would cost.
type BudgetRequest struct {
	Interval Interval
	Bytes    int64
	Seq      int
}

// PlanBudget walks requests in time order and admits those whose cost fits the
// allowance.
//
// Two limits combine. The configured budget is a hard ceiling on everything this
// job may copy, so SpentBytes never exceeds BudgetBytes. The sliding window
// supplies a time-local allowance: the bytes the link could move in one window
// at the bandwidth estimated around that interval. The effective allowance is
// the smaller of the two. When bandwidth falls, intervals stop being admitted
// even though budget remains, and each deferral records the exact shortfall so
// a later run can pick the interval up. Everything is integer arithmetic and
// the request order is explicit, so identical inputs give identical decisions.
func PlanBudget(requests []BudgetRequest, budget int64, samples []BandwidthSample, window SlidingWindow, part string) BudgetPlan {
	plan := BudgetPlan{BudgetBytes: budget}
	if budget < 0 {
		budget = 0
	}
	spendable := budget
	sorted := append([]BudgetRequest(nil), requests...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Interval.Start != sorted[j].Interval.Start {
			return sorted[i].Interval.Start < sorted[j].Interval.Start
		}
		return sorted[i].Seq < sorted[j].Seq
	})
	for _, r := range sorted {
		plan.NeededBytes += r.Bytes
		rate, _ := window.Estimate(samples, r.Interval.Start)
		available := spendable
		if capacity, ok := window.Capacity(samples, r.Interval.Start); ok && capacity < available {
			available = capacity
		}
		if available < 0 {
			available = 0
		}
		d := BudgetDecision{
			Interval: r.Interval, Need: r.Bytes, Rate: rate,
			Available: available, After: available,
		}
		if r.Bytes <= available {
			spendable -= r.Bytes
			plan.SpentBytes += r.Bytes
			d.Allowed = true
			d.After = spendable
			plan.Decisions = append(plan.Decisions, d)
			continue
		}
		d.Allowed = false
		plan.Decisions = append(plan.Decisions, d)
		plan.Deferred = append(plan.Deferred, r.Interval)
		a := newAnomaly(CodeBudgetDeferred, StageRestore, part, -1, "budget")
		a.Interval = r.Interval
		a.Expected = fmt.Sprintf("allowance>=%d", r.Bytes)
		a.Actual = fmt.Sprintf("available=%d shortfall=%d budget_left=%d", available, r.Bytes-available, spendable)
		a.Message = "recovery interval deferred by byte budget"
		a.Recoverable = true
		plan.Anomalies = append(plan.Anomalies, a)
	}
	plan.Deferred = MergeIntervalsTouching(plan.Deferred)
	SortAnomalies(plan.Anomalies)
	return plan
}

// satMul multiplies non-negative int64 values, saturating at MaxInt64 instead
// of wrapping. Negative inputs yield zero.
func satMul(a, b int64) int64 {
	if a <= 0 || b <= 0 {
		return 0
	}
	if a > math.MaxInt64/b {
		return math.MaxInt64
	}
	return a * b
}

func satAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}
