// Package validate independently re-checks a completed delivery. It never
// trusts upstream bookkeeping: counts, time/byte deviations, the quality gate
// and the budget are all recomputed from the raw rebuilt state and worker
// entries, and any inconsistency rejects the result with a coded failure.
package validate

import (
	"fmt"

	"mediatrace/internal/ingest"
	"mediatrace/internal/planner"
	"mediatrace/internal/rebuild"
	"mediatrace/internal/worker"
)

// Tolerances for recomputed values. Exact integer math is expected; these
// bounds only guard against drift between planner and worker cost models.
const (
	MaxByteDeviation int64 = 0
	MaxTimeDeviation int64 = 0 // all time math is integer ns
)

// Failure is one rejection reason with its position and measured deviation.
type Failure struct {
	Code      string `json:"code"`
	Position  string `json:"position"` // e.g. "entry[3]" or "plan"
	Deviation int64  `json:"deviation"`
	Detail    string `json:"detail"`
}

// Report is the validator verdict.
type Report struct {
	Passed     bool          `json:"passed"`
	Failures   []Failure     `json:"failures"`
	ChecksRun  int           `json:"checks_run"`
	InputBytes int64         `json:"input_bytes"`
	OutputBytes int64        `json:"output_bytes"`
	ByteDelta  int64         `json:"byte_delta"`
}

// Check runs every verification and returns the full verdict.
func Check(st *rebuild.State, m rebuild.Metrics, plan *planner.Plan, res *worker.Result) Report {
	r := Report{InputBytes: m.InputBytes, OutputBytes: res.TotalOutputBytes}
	r.ByteDelta = res.TotalOutputBytes - m.InputBytes

	add := func(code, pos string, deviation int64, format string, args ...any) {
		r.Failures = append(r.Failures, Failure{
			Code: code, Position: pos, Deviation: deviation,
			Detail: fmt.Sprintf(format, args...),
		})
	}

	// 1. Plan feasibility and color ambiguity.
	r.ChecksRun++
	if plan == nil || !plan.Feasible || plan.Selected == nil {
		add(ingest.CodeInfeasible, "plan", 0, "no feasible candidate selected")
	}
	r.ChecksRun++
	if st.Color.Ambiguous {
		add(ingest.CodeColorAmbiguous, "color", 0,
			"conflicting MXF/MP4 color descriptions without a policy")
	}

	// 2. Mapping count must equal the rebuilt point count.
	r.ChecksRun++
	if len(res.Entries) != len(st.Points) {
		add(ingest.CodeValidation, "mapping",
			int64(len(res.Entries)-len(st.Points)),
			"entry count %d != point count %d", len(res.Entries), len(st.Points))
	}

	// 3. Per-entry time and identity consistency against the state.
	r.ChecksRun++
	for i, e := range res.Entries {
		if i >= len(st.Points) {
			break
		}
		pt := st.Points[i]
		pos := fmt.Sprintf("entry[%d]", i)
		if e.ItemID != pt.ItemID {
			add(ingest.CodeValidation, pos, int64(e.ItemID-pt.ItemID),
				"item id %d != state %d", e.ItemID, pt.ItemID)
		}
		if d := e.MediaNanos - pt.MediaNanos; d != MaxTimeDeviation {
			add(ingest.CodeValidation, pos, d, "media time deviation %d ns", d)
		}
		if d := e.LateNanos - (pt.EventNanos - pt.MediaNanos); d != 0 {
			add(ingest.CodeValidation, pos, d, "lateness deviation %d ns", d)
		}
		if e.SourceOffset != pt.SourceOffset {
			add(ingest.CodeValidation, pos, e.SourceOffset-pt.SourceOffset,
				"source offset drift on item %d", e.ItemID)
		}
	}

	// 4. Byte accounting: worker output must match the planner's cost.
	r.ChecksRun++
	if plan != nil && plan.Feasible && plan.Selected != nil {
		if d := res.TotalOutputBytes - plan.Selected.DeliverBytes; d != MaxByteDeviation {
			add(ingest.CodeValidation, "bytes", d,
				"output %d deviates from planned %d by %d",
				res.TotalOutputBytes, plan.Selected.DeliverBytes, d)
		}
		// Budget is a hard limit.
		if res.TotalOutputBytes > plan.Budget {
			add(ingest.CodeInfeasible, "budget",
				res.TotalOutputBytes-plan.Budget,
				"output %d exceeds budget %d", res.TotalOutputBytes, plan.Budget)
		}
	}

	// 5. Quality gate recomputed from the entries themselves.
	r.ChecksRun++
	coverage := entryCoverage(res)
	if coverage < planGate(plan).MinCoverage {
		add(ingest.CodeValidation, "quality", int64((coverage-planGate(plan).MinCoverage)*1000),
			"coverage %.3f below gate %.3f", coverage, planGate(plan).MinCoverage)
	}
	if m.MaxLateNanos > planGate(plan).MaxLateNanos {
		add(ingest.CodeValidation, "lateness",
			m.MaxLateNanos-planGate(plan).MaxLateNanos,
			"worst late %d exceeds gate %d", m.MaxLateNanos, planGate(plan).MaxLateNanos)
	}

	// 6. No task failure may be delivered silently.
	r.ChecksRun++
	for _, f := range res.Failed {
		add(f.Code, fmt.Sprintf("entry[%d]", f.Index), 0,
			"worker failure on item %d: %s", f.ItemID, f.Detail)
	}

	r.Passed = len(r.Failures) == 0
	return r
}

func entryCoverage(res *worker.Result) float64 {
	if len(res.Entries) == 0 {
		return 0
	}
	ok := 0
	for _, e := range res.Entries {
		if e.Status == ingest.CodeOK && e.EventNanos != 0 {
			ok++
		}
	}
	return float64(ok) / float64(len(res.Entries))
}

func planGate(plan *planner.Plan) planner.QualityGate {
	if plan == nil {
		return planner.DefaultGate()
	}
	return plan.Gate
}
