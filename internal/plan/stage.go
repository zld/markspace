// Package plan defines the processing stage state machine and the
// parameters shared by every subsystem. A stage moves strictly forward:
//
//	Pending -> Running -> Rendered -> Committed
//	                \-> (failure/cancel) -> Failed
//
// Re-running a job resumes from whatever durable state it finds:
// Rendered-but-uncommitted outputs are verified before being finalized,
// and Failed/Pending work is redone, never silently skipped.
package plan

// State is the durable lifecycle state of one stage.
type State string

const (
	StatePending  State = "pending"
	StateRunning  State = "running"
	StateRendered State = "rendered"
	StateCommitted State = "committed"
	StateFailed   State = "failed"
	StateCanceled State = "canceled"
)

// CanTransition reports whether moving from s to next is legal. The
// graph is forward-only apart from recovery resets (Running -> Pending).
func CanTransition(s, next State) bool {
	switch s {
	case StatePending:
		return next == StateRunning || next == StateCanceled
	case StateRunning:
		return next == StateRendered || next == StateFailed ||
			next == StateCanceled || next == StatePending
	case StateRendered:
		return next == StateCommitted || next == StateFailed ||
			next == StateCanceled || next == StatePending
	case StateCommitted:
		return false // terminal
	case StateFailed, StateCanceled:
		return next == StatePending // explicit retry only
	}
	return false
}

// IsTerminal reports whether no further transition is possible.
func (s State) IsTerminal() bool { return s == StateCommitted }

// Params captures the processing settings that influence render output.
// It is hashed into cache keys and stored in the recovery index so a
// parameter change forces reprocessing.
type Params struct {
	TargetKbps int    `json:"target_kbps"`
	Workers    int    `json:"workers"`
	Overlap    string `json:"overlap_policy"`
	Codec      string `json:"codec"`
}
