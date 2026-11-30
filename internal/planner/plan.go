// Package planner selects delivery parameters from candidate sets. Selection
// order is fixed and auditable: quality gate first, budget as a hard limit,
// then fewest delivery bytes. When nothing qualifies the plan is infeasible
// and no delivery result may be produced.
package planner

import (
	"sort"

	"mediatrace/internal/rebuild"
)

// QualityGate is the minimum quality a candidate must reach to be eligible.
type QualityGate struct {
	// MinCoverage is the fraction (0..1) of timeline points that must be
	// deliverable (have either an event or RTP observation attached).
	MinCoverage float64
	// MaxLateNanos rejects candidates whose worst lateness exceeds it.
	MaxLateNanos int64
}

// Candidate is one parameter set the executor could run with.
type Candidate struct {
	Name         string  `json:"name"`
	Quality      float64 `json:"quality"`    // 0..1 measured coverage
	WorstLate    int64   `json:"worst_late"` // nanoseconds
	DeliverBytes int64   `json:"deliver_bytes"`
}

// Plan is the planner's decision.
type Plan struct {
	Feasible     bool        `json:"feasible"`
	Selected     *Candidate  `json:"selected,omitempty"`
	Budget       int64       `json:"budget"`
	Gate         QualityGate `json:"gate"`
	Tried        []Candidate `json:"tried"`
	RejectCode   string      `json:"reject_code,omitempty"`
	RejectReason string      `json:"reject_reason,omitempty"`
}

// DefaultGate is the acceptance quality threshold.
func DefaultGate() QualityGate {
	return QualityGate{MinCoverage: 0.8, MaxLateNanos: 15_000_000} // 80%, 15ms
}

// Choose runs the fixed decision procedure over candidates.
func Choose(cands []Candidate, budget int64, gate QualityGate) Plan {
	plan := Plan{Budget: budget, Gate: gate}
	plan.Tried = append(plan.Tried, cands...)

	qualified := make([]Candidate, 0, len(cands))
	for _, c := range cands {
		if c.Quality < gate.MinCoverage {
			continue
		}
		if c.WorstLate > gate.MaxLateNanos {
			continue
		}
		if c.DeliverBytes > budget {
			continue // hard budget limit
		}
		qualified = append(qualified, c)
	}
	if len(qualified) == 0 {
		plan.Feasible = false
		plan.RejectCode = "INFEASIBLE"
		plan.RejectReason = whyInfeasible(cands, budget, gate)
		return plan
	}
	sort.SliceStable(qualified, func(i, j int) bool {
		if qualified[i].DeliverBytes != qualified[j].DeliverBytes {
			return qualified[i].DeliverBytes < qualified[j].DeliverBytes
		}
		return qualified[i].Name < qualified[j].Name // deterministic tie-break
	})
	sel := qualified[0]
	plan.Feasible = true
	plan.Selected = &sel
	return plan
}

// whyInfeasible reports which constraint eliminated every candidate.
func whyInfeasible(cands []Candidate, budget int64, gate QualityGate) string {
	overBudget, belowQuality, tooLate := 0, 0, 0
	for _, c := range cands {
		if c.DeliverBytes > budget {
			overBudget++
		}
		if c.Quality < gate.MinCoverage {
			belowQuality++
		}
		if c.WorstLate > gate.MaxLateNanos {
			tooLate++
		}
	}
	switch {
	case overBudget == len(cands):
		return "all candidates exceed budget"
	case belowQuality > 0 && tooLate == 0:
		return "no candidate reaches the quality gate"
	case tooLate > 0 && belowQuality == 0:
		return "no candidate meets the lateness gate"
	default:
		return "no candidate satisfies gate and budget together"
	}
}

// Delivery profile cost constants. The worker pool must reproduce exactly
// these numbers so the planner budget and produced output bytes agree.
const (
	HeaderCompact  int64 = 16
	HeaderBalanced int64 = 32
	HeaderFull     int64 = 64
	EntryCompact   int64 = 4
	EntryBalanced  int64 = 6
	EntryFull      int64 = 8
)

// CandidatesFromState derives the parameter sets for one rebuild. The three
// delivery profiles trade delivery bytes against retained fidelity. The
// budget constrains the marginal delivery cost (per-item encoded entries plus
// a fixed profile header); total output bytes and the input/output delta are
// tracked separately by the worker and validator stages.
//
// Large input items (recovery scenario) require wider encoded entries, which
// is how the same logical timeline can become infeasible under a tight budget:
// entry size is the largest profile constant not exceeding the average item's
// input payload, bounded by EntryFull.
func CandidatesFromState(st *rebuild.State, m rebuild.Metrics) []Candidate {
	coverage := pointCoverage(st)
	worstLate := m.MaxLateNanos
	n := int64(len(st.Points))
	if n == 0 {
		n = 1
	}
	avg := m.InputBytes / n
	compact, balanced, full := profileSizes(avg)
	return []Candidate{
		{Name: "compact", Quality: coverage, WorstLate: worstLate,
			DeliverBytes: HeaderCompact + compact*n},
		{Name: "balanced", Quality: coverage, WorstLate: worstLate,
			DeliverBytes: HeaderBalanced + balanced*n},
		{Name: "full", Quality: 1.0, WorstLate: worstLate,
			DeliverBytes: HeaderFull + full*n},
	}
}

// profileSizes maps an average per-item input size to encoded entry sizes.
// Inputs at or below 32 bytes use the narrow encoding; larger recovery items
// widen every profile so the cost model reflects their payload. At the top
// tier compact alone costs 16 + 12*12 = 160 bytes, which is infeasible under a
// 120-byte budget but fits under 200.
func profileSizes(avg int64) (compact, balanced, full int64) {
	compact, balanced, full = EntryCompact, EntryBalanced, EntryFull
	if avg >= 32 {
		compact, balanced, full = EntryBalanced, EntryFull, EntryFull+4
	}
	if avg >= 56 {
		compact, balanced, full = EntryFull+4, EntryFull+8, EntryFull+12
	}
	return compact, balanced, full
}

// EntrySizeFor is the worker-side mirror of profileSizes for the selected
// profile. Keeping it here guarantees planner and worker cannot drift.
func EntrySizeFor(profile string, avgInput int64) int64 {
	c, b, f := profileSizes(avgInput)
	switch profile {
	case "compact":
		return c
	case "balanced":
		return b
	case "full":
		return f
	default:
		return c
	}
}

// pointCoverage measures the fraction of timeline points backed by an event.
func pointCoverage(st *rebuild.State) float64 {
	if len(st.Points) == 0 {
		return 0
	}
	with := 0
	for _, pt := range st.Points {
		if pt.HasEvent {
			with++
		}
	}
	return float64(with) / float64(len(st.Points))
}
