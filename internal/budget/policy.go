// Package budget applies the kernel's three-way priority.
//
// Quality gates outrank the processing budget, and the processing budget
// outranks size optimisation. Concretely:
//
//   - a quality violation stops the run even if there is budget left, and the
//     quality gate is never lowered to fit a budget,
//   - an exhausted budget stops the run without publishing a partial release,
//   - size trimming is only considered while every quality gate passes and
//     the budget is not exhausted.
package budget

import (
	"fmt"

	"media-check/internal/fault"
)

// Gate is one quality threshold.
type Gate struct {
	Name  string
	Value float64
	Limit float64
	// HigherIsBetter marks minimum-style gates.
	HigherIsBetter bool
}

// Pass reports whether the gate is satisfied.
func (g Gate) Pass() bool {
	if g.HigherIsBetter {
		return g.Value >= g.Limit
	}
	return g.Value <= g.Limit
}

// Policy is the ordered decision table.
type Policy struct {
	Quality     []Gate
	SpentMS     int64
	BudgetMS    int64
	Bytes       int64
	TargetBytes int64
}

// Decision explains what the pipeline may do next.
type Decision struct {
	Stop     bool
	Optimise bool
	Reason   string
	Violated string
}

// Evaluate returns the decision. It checks quality before budget so that an
// overflowing budget can never mask a quality failure.
func (p *Policy) Evaluate() Decision {
	for _, g := range p.Quality {
		if !g.Pass() {
			return Decision{Stop: true, Violated: g.Name,
				Reason: fmt.Sprintf("quality gate %s: %v (limit %v)", g.Name, g.Value, g.Limit)}
		}
	}
	if p.BudgetMS > 0 && p.SpentMS > p.BudgetMS {
		return Decision{Stop: true, Reason: fmt.Sprintf(
			"processing budget exhausted: %dms spent of %dms", p.SpentMS, p.BudgetMS)}
	}
	if p.TargetBytes > 0 && p.Bytes > p.TargetBytes {
		return Decision{Optimise: true, Reason: fmt.Sprintf(
			"size %d exceeds target %d; optimisation permitted", p.Bytes, p.TargetBytes)}
	}
	return Decision{}
}

// Enforce turns a stop decision into the correct error code: a quality
// violation is always reported as a quality error, never as a budget error,
// because the remedies differ.
func (p *Policy) Enforce() error {
	d := p.Evaluate()
	if !d.Stop {
		return nil
	}
	if d.Violated != "" {
		return fault.New(fault.CodeQualityThreshold, fault.OffsetUnknown, "%s", d.Reason)
	}
	return fault.New(fault.CodeBudgetExceeded, fault.OffsetUnknown, "%s", d.Reason)
}

// Summary renders the policy for terminal output.
func (p *Policy) Summary() string {
	return fmt.Sprintf("quality-gates=%d spent-ms=%d budget-ms=%d bytes=%d target=%d",
		len(p.Quality), p.SpentMS, p.BudgetMS, p.Bytes, p.TargetBytes)
}
