// Package pipeline orders processing by track dependencies and runs each stage
// as an idempotent publish: a stage whose artifact is already recorded is
// reused instead of recomputed, and a stage is never published twice.
package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"mediasync/internal/fault"
	"mediasync/internal/store"
	"mediasync/internal/timeline"
)

// Stage is one unit of work bound to a track of the graph.
type Stage struct {
	// Key is the journal stage key, unique within a task.
	Key string
	// Track is the track this stage renders; zero for graph-wide stages.
	Track uint32
	// Produce computes the artifact bytes.
	Produce func(ctx context.Context) ([]byte, error)
	// Verify runs after Produce for a freshly produced artifact. It returns a
	// report that, when it has errors, stops the stage before publishing.
	Verify func(content []byte) fault.Report
}

// Result is the per-stage outcome.
type Result struct {
	Key     string       `json:"key"`
	Track   uint32       `json:"track"`
	Action  store.Action `json:"action"`
	SHA256  string       `json:"sha256"`
	Size    int64        `json:"size"`
	Faults  fault.Report `json:"faults"`
	Skipped bool         `json:"skipped"`
	Err     string       `json:"error,omitempty"`
	// ErrReal is the underlying error, for callers that classify failures.
	ErrReal error `json:"-"`
	// Stopped is true when execution halted at this stage.
	Stopped bool `json:"stopped,omitempty"`
}

// Report is the pipeline outcome.
type Report struct {
	Task     string       `json:"task"`
	Order    []uint32     `json:"order"`
	Stages   []Result     `json:"stages"`
	Faults   fault.Report `json:"faults"`
	Store    store.Stats  `json:"store"`
	Complete bool         `json:"complete"`
}

// Errors counts error faults across every stage plus graph validation.
func (r Report) Errors() int {
	n := r.Faults.Errors()
	for _, s := range r.Stages {
		n += s.Faults.Errors()
	}
	return n
}

// Options controls a run.
type Options struct {
	// FailFast stops at the first stage error.
	FailFast bool
	// ContinueOnError keeps going after a stage fails, so asset defects in
	// later stages are still reported. Persistence errors always stop the run.
	ContinueOnError bool
	// MaxStages bounds how many stages may be registered.
	MaxStages int
}

// Plan validates the graph and returns the processing order, then checks that
// every registered stage has a live track and no two stages share a key.
func Plan(g *timeline.Graph, stages []Stage) ([]uint32, fault.Report) {
	rep := fault.Report{Stage: "pipeline"}
	order, graphRep := g.TopoOrder()
	rep.Faults = append(rep.Faults, graphRep.Faults...)
	if graphRep.HasErrors() {
		return nil, rep
	}
	pos := make(map[uint32]int, len(order))
	for i, id := range order {
		pos[id] = i
	}
	keys := map[string]bool{}
	for _, st := range stages {
		if st.Key == "" {
			rep.Add(fault.Fault{Kind: fault.KindMissingAnchor, Detail: "stage with empty key"})
			continue
		}
		if keys[st.Key] {
			rep.Add(fault.Fault{Kind: fault.KindPublishConflict, Detail: fmt.Sprintf("duplicate stage key %q", st.Key)})
		}
		keys[st.Key] = true
		if st.Track != 0 {
			if _, ok := pos[st.Track]; !ok {
				rep.Add(fault.Fault{Kind: fault.KindMissingAnchor, TrackID: st.Track, HasTrack: true,
					Detail: fmt.Sprintf("stage %q is bound to a track outside the graph", st.Key)})
			}
		}
		if st.Produce == nil {
			rep.Add(fault.Fault{Kind: fault.KindMissingAnchor, Detail: fmt.Sprintf("stage %q has no producer", st.Key)})
		}
	}
	return order, rep
}

// Run plans and executes stages in dependency order. Stages are sorted by track
// order and then by key so reruns execute in an identical sequence. The store
// provides idempotent publishing; a context cancellation stops between stages.
func Run(ctx context.Context, g *timeline.Graph, st *store.Store, stages []Stage, opts Options) Report {
	rep := Report{Task: st.Task()}
	if opts.MaxStages <= 0 {
		opts.MaxStages = 1 << 12
	}
	if len(stages) > opts.MaxStages {
		rep.Faults.Add(fault.Fault{Kind: fault.KindIllegalLength,
			Detail: fmt.Sprintf("%d stages exceed the limit of %d", len(stages), opts.MaxStages)})
		return rep
	}
	order, planRep := Plan(g, stages)
	rep.Order = order
	rep.Faults.Faults = append(rep.Faults.Faults, planRep.Faults...)
	if planRep.HasErrors() {
		return rep
	}
	pos := make(map[uint32]int, len(order))
	for i, id := range order {
		pos[id] = i
	}
	sorted := append([]Stage(nil), stages...)
	sort.SliceStable(sorted, func(i, j int) bool {
		ti, tj := pos[sorted[i].Track], pos[sorted[j].Track]
		if sorted[i].Track == 0 {
			ti = -1
		}
		if sorted[j].Track == 0 {
			tj = -1
		}
		if ti != tj {
			return ti < tj
		}
		return sorted[i].Key < sorted[j].Key
	})

	for _, stage := range sorted {
		res := Result{Key: stage.Key, Track: stage.Track}
		if err := ctx.Err(); err != nil {
			res.Err = err.Error()
			res.Skipped = true
			rep.Stages = append(rep.Stages, res)
			rep.Complete = false
			return rep
		}
		res, err := runStage(ctx, st, stage)
		if err != nil {
			res.Stopped = true
		}
		rep.Stages = append(rep.Stages, res)
		if err != nil && (opts.FailFast || isFatal(err)) {
			rep.Complete = false
			rep.Store = st.Stats()
			return rep
		}
	}
	rep.Store = st.Stats()
	rep.Complete = rep.Errors() == 0
	return rep
}

// isFatal reports whether a stage error is a persistence failure that makes
// further publishing untrustworthy.
func isFatal(err error) bool {
	return errors.Is(err, store.ErrCrash) || errors.Is(err, store.ErrArtifactMismatch) ||
		errors.Is(err, store.ErrPublishConflict) || errors.Is(err, store.ErrCorruptJournal)
}

// runStage is the idempotent publish for one stage.
func runStage(ctx context.Context, st *store.Store, stage Stage) (Result, error) {
	res := Result{Key: stage.Key, Track: stage.Track}
	content, err := stage.Produce(ctx)
	if err != nil {
		res.Err = err.Error()
		res.ErrReal = err
		res.Faults.Add(fault.Fault{Kind: fault.KindStageStopped, Detail: err.Error()})
		return res, err
	}
	if stage.Verify != nil {
		res.Faults = stage.Verify(content)
		if res.Faults.HasErrors() {
			res.Err = "stage verification failed"
			return res, fmt.Errorf("pipeline: stage %q verification failed with %d errors", stage.Key, res.Faults.Errors())
		}
	}
	entry, action, err := st.Publish(stage.Key, content)
	res.Action = action
	if err != nil {
		res.Err = err.Error()
		res.ErrReal = err
		res.Faults.Add(fault.Fault{Kind: fault.KindStageStopped, Detail: err.Error()})
		return res, err
	}
	res.SHA256 = entry.SHA256
	res.Size = entry.Size
	return res, nil
}

// MarshalReport renders a report deterministically.
func MarshalReport(rep Report) ([]byte, error) {
	sorted := append([]Result(nil), rep.Stages...)
	return json.MarshalIndent(struct {
		Task     string        `json:"task"`
		Order    []uint32      `json:"order"`
		Complete bool          `json:"complete"`
		Stages   []Result      `json:"stages"`
		Faults   []fault.Fault `json:"faults"`
		Store    store.Stats   `json:"store"`
	}{rep.Task, rep.Order, rep.Complete, sorted, rep.Faults.Sorted(), rep.Store}, "", "  ")
}
