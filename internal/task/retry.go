package task

import (
	"fmt"

	"mediacross/internal/report"
)

// Recovery describes a retry of a previously failed graph.
type Recovery struct {
	// Initial is the run whose failure is being retried.
	Initial *Run
	// Retried is the run performed by Retry.
	Retried *Run
	// RootCause is the node that originally failed.
	RootCause string
	// Recovered reports whether the retried graph completed without failure.
	Recovered bool
	// Reproduced reports whether the retry failed at the same node with the same
	// reason.
	Reproduced bool
}

// Retry re-executes a graph against the same ledger after a failure.
//
// Nodes whose side effects were committed before the failure are reused from
// the ledger: Retry never repeats a write. A recovering run therefore produces
// exactly the same digests as a clean run of the same graph.
func Retry(initial *Run, g *Graph, ledger Ledger) (*Recovery, error) {
	failed, ok := initial.Failed()
	if !ok {
		return nil, ErrNoRecovery
	}
	retried := g.Execute(ledger)
	rec := &Recovery{Initial: initial, Retried: retried, RootCause: failed.ID}
	after, stillFailed := retried.Failed()
	switch {
	case !stillFailed:
		rec.Recovered = true
	default:
		rec.Reproduced = after.ID == failed.ID && sameErr(after.Err, failed.Err)
	}
	return rec, nil
}

func sameErr(a, b error) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Error() == b.Error()
}

// BlockedReport renders the first blocked node, which is what a downstream
// operator needs in order to know where to intervene.
func (r *Run) BlockedReport() error {
	if r.FirstBlocked == nil {
		return nil
	}
	return report.New(report.StageTask, report.ClassDependencyBlocked,
		"first blocked node %q", r.FirstBlocked.ID).
		WithDetail("%s", r.FirstBlocked.Reason)
}

// Describe renders a recovery in stable text without paths or timings.
func (rec *Recovery) Describe() string {
	switch {
	case rec.Recovered:
		return fmt.Sprintf("recovered root=%s", rec.RootCause)
	case rec.Reproduced:
		return fmt.Sprintf("blocked root=%s reason=%s", rec.RootCause, rec.firstBlockedReason())
	default:
		return fmt.Sprintf("failed root=%s", rec.RootCause)
	}
}

func (rec *Recovery) firstBlockedReason() string {
	if rec.Retried.FirstBlocked != nil {
		return rec.Retried.FirstBlocked.Reason
	}
	if o, ok := rec.Retried.Failed(); ok && o.Err != nil {
		return o.Err.Error()
	}
	return "unknown"
}

// Digests returns the stable digest sequence of the run in topological order.
func (r *Run) Digests() []string {
	out := make([]string, 0, len(r.Outcomes))
	for _, o := range r.Outcomes {
		out = append(out, o.ID+"="+o.Digest)
	}
	return out
}
