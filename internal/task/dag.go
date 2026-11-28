// Package task schedules the media pipeline as a deterministic DAG.
//
// Each node has a content-addressed idempotency key derived from its parameters
// and the keys of its dependencies. A node's side effect is recorded in a
// Ledger under that key; re-running the DAG (a retry) therefore never repeats a
// committed side effect, and the results of a recovering run are identical to a
// clean run with the same inputs.
package task

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"mediacross/internal/report"
)

// Status is a node's outcome.
type Status string

const (
	StatusPending Status = "pending"
	StatusOK      Status = "ok"
	StatusFailed  Status = "failed"
	StatusBlocked Status = "blocked"
	StatusSkipped Status = "skipped"
)

// Func is a node's operation. It returns a stable digest of the value it
// produced; the digest participates in downstream keys.
type Func func() (digest string, err error)

// Node is one unit of work.
type Node struct {
	// ID is unique within a graph.
	ID string
	// Deps lists node IDs that must succeed first.
	Deps []string
	// Params is any deterministic description of the node's configuration. It
	// is hashed into the idempotency key.
	Params string
	// Fn performs the work. It must be safe to call after a previous failure.
	Fn Func
	// Pure marks a node with no external side effect. Pure nodes always execute
	// so their in-memory outputs stay available to dependents; only side-effect
	// nodes are short-circuited by the ledger.
	Pure bool
}

// Graph is a validated DAG.
type Graph struct {
	nodes map[string]*Node
	order []string
}

// NewGraph validates the nodes and computes a deterministic topological order.
// Ties are broken by node ID so scheduling never depends on map iteration.
func NewGraph(nodes []Node) (*Graph, error) {
	g := &Graph{nodes: map[string]*Node{}}
	for i := range nodes {
		n := nodes[i]
		if n.ID == "" {
			return nil, report.New(report.StageTask, report.ClassManifestInvalid, "node with empty id")
		}
		if _, dup := g.nodes[n.ID]; dup {
			return nil, report.New(report.StageTask, report.ClassManifestInvalid,
				"duplicate node id %q", n.ID)
		}
		if n.Fn == nil {
			return nil, report.New(report.StageTask, report.ClassManifestInvalid,
				"node %q has no function", n.ID)
		}
		ncopy := n
		g.nodes[n.ID] = &ncopy
	}
	// Kahn's algorithm with a sorted ready set.
	indeg := map[string]int{}
	rdeps := map[string][]string{}
	for id, n := range g.nodes {
		indeg[id] = len(n.Deps)
		for _, d := range n.Deps {
			if _, ok := g.nodes[d]; !ok {
				return nil, report.New(report.StageTask, report.ClassDependencyBlocked,
					"node %q depends on unknown node %q", id, d)
			}
			rdeps[d] = append(rdeps[d], id)
		}
	}
	var ready []string
	for id, n := range g.nodes {
		if len(n.Deps) == 0 {
			ready = append(ready, id)
		}
	}
	sort.Strings(ready)
	seen := map[string]bool{}
	for len(ready) > 0 {
		id := ready[0]
		ready = ready[1:]
		g.order = append(g.order, id)
		seen[id] = true
		var next []string
		for _, r := range rdeps[id] {
			indeg[r]--
			if indeg[r] == 0 {
				next = append(next, r)
			}
		}
		sort.Strings(next)
		ready = append(ready, next...)
		sort.Strings(ready)
	}
	if len(g.order) != len(g.nodes) {
		return nil, report.New(report.StageTask, report.ClassDependencyBlocked,
			"graph contains a cycle")
	}
	return g, nil
}

// Order returns the deterministic topological order.
func (g *Graph) Order() []string { return append([]string(nil), g.order...) }

// Key computes the idempotency key of a node from its params and the keys of
// its dependencies. Dependencies must already have keys.
func (g *Graph) Key(id string, keys map[string]string) (string, error) {
	n, ok := g.nodes[id]
	if !ok {
		return "", report.New(report.StageTask, report.ClassManifestInvalid, "unknown node %q", id)
	}
	parts := make([]string, 0, len(n.Deps))
	for _, d := range n.Deps {
		k, ok := keys[d]
		if !ok {
			return "", report.New(report.StageTask, report.ClassDependencyBlocked,
				"node %q has no key for dependency %q", id, d)
		}
		parts = append(parts, d+"="+k)
	}
	sort.Strings(parts)
	h := sha256.New()
	fmt.Fprintf(h, "id=%s\nparams=%s\ndeps=%s", n.ID, n.Params, strings.Join(parts, ","))
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Record is a committed side effect.
type Record struct {
	Key    string
	Digest string
}

// Ledger persists committed side effects by idempotency key.
type Ledger interface {
	// Get returns the committed record for key, if any.
	Get(key string) (Record, bool)
	// Put records a committed side effect. It must not overwrite an existing
	// record for the same key with different content: a changed digest under an
	// unchanged key means the operation was not idempotent.
	Put(rec Record) error
}

// MemoryLedger is an in-process ledger used by the demo entry point and tests.
type MemoryLedger struct {
	records map[string]Record
	// PutCount counts actual stored records, letting a test prove a retry did
	// not repeat a side effect.
	PutCount int
}

// NewMemoryLedger builds an empty ledger.
func NewMemoryLedger() *MemoryLedger { return &MemoryLedger{records: map[string]Record{}} }

// Get implements Ledger.
func (l *MemoryLedger) Get(key string) (Record, bool) {
	rec, ok := l.records[key]
	return rec, ok
}

// Put implements Ledger.
func (l *MemoryLedger) Put(rec Record) error {
	if existing, ok := l.records[rec.Key]; ok {
		if existing.Digest != rec.Digest {
			return report.New(report.StageTask, report.ClassInternal,
				"idempotency key %s produced digest %s after %s", rec.Key, rec.Digest, existing.Digest)
		}
		return nil
	}
	l.records[rec.Key] = rec
	l.PutCount++
	return nil
}

// Outcome describes what happened to one node.
type Outcome struct {
	ID     string
	Status Status
	Key    string
	Digest string
	Err    error
	// Reused is true when the outcome came from the ledger rather than a fresh
	// execution.
	Reused bool
}

// BlockedNode describes the first node prevented from running by an upstream
// failure, in topological order.
type BlockedNode struct {
	ID     string
	Reason string
	// FailedDep is the direct dependency whose failure blocked this node.
	FailedDep string
}

// Run is the result of one execution pass.
type Run struct {
	Outcomes []Outcome
	Blocked  []BlockedNode
	// FirstBlocked is the earliest blocked node in topological order.
	FirstBlocked *BlockedNode
}

// Outcome returns the outcome for a node.
func (r *Run) Outcome(id string) (Outcome, bool) {
	for _, o := range r.Outcomes {
		if o.ID == id {
			return o, true
		}
	}
	return Outcome{}, false
}

// Failed returns the first failed node, if any.
func (r *Run) Failed() (Outcome, bool) {
	for _, o := range r.Outcomes {
		if o.Status == StatusFailed {
			return o, true
		}
	}
	return Outcome{}, false
}

// Execute runs the graph in topological order. A node whose dependency failed
// or was blocked is not called and is reported as blocked with the chain's
// reason. Committed nodes are reused from the ledger.
func (g *Graph) Execute(ledger Ledger) *Run {
	run := &Run{}
	status := map[string]Status{}
	reason := map[string]string{}
	keys := map[string]string{}
	digests := map[string]string{}
	for _, id := range g.order {
		n := g.nodes[id]
		key, err := g.Key(id, keys)
		if err != nil {
			run.Outcomes = append(run.Outcomes, Outcome{ID: id, Status: StatusFailed, Err: err})
			status[id] = StatusFailed
			reason[id] = err.Error()
			continue
		}
		keys[id] = key
		// Block if any dependency did not succeed.
		if dep, why := firstBadDep(n, status, reason); dep != "" {
			run.Outcomes = append(run.Outcomes, Outcome{ID: id, Status: StatusBlocked, Key: key})
			status[id] = StatusBlocked
			reason[id] = why
			run.Blocked = append(run.Blocked, BlockedNode{ID: id, Reason: why, FailedDep: dep})
			continue
		}
		if rec, ok := ledger.Get(key); ok && !n.Pure {
			digests[id] = rec.Digest
			status[id] = StatusOK
			run.Outcomes = append(run.Outcomes, Outcome{
				ID: id, Status: StatusOK, Key: key, Digest: rec.Digest, Reused: true,
			})
			continue
		}
		digest, err := n.Fn()
		if err != nil {
			run.Outcomes = append(run.Outcomes, Outcome{ID: id, Status: StatusFailed, Key: key, Err: err})
			status[id] = StatusFailed
			reason[id] = err.Error()
			continue
		}
		if !n.Pure {
			if err := ledger.Put(Record{Key: key, Digest: digest}); err != nil {
				run.Outcomes = append(run.Outcomes, Outcome{ID: id, Status: StatusFailed, Key: key, Err: err})
				status[id] = StatusFailed
				reason[id] = err.Error()
				continue
			}
		}
		digests[id] = digest
		status[id] = StatusOK
		run.Outcomes = append(run.Outcomes, Outcome{ID: id, Status: StatusOK, Key: key, Digest: digest})
	}
	for i := range run.Blocked {
		run.FirstBlocked = &run.Blocked[i]
		break
	}
	return run
}

func firstBadDep(n *Node, status map[string]Status, reason map[string]string) (dep, why string) {
	for _, d := range n.Deps {
		switch status[d] {
		case StatusFailed:
			return d, fmt.Sprintf("dependency %q failed: %s", d, reason[d])
		case StatusBlocked:
			return d, fmt.Sprintf("dependency %q was blocked: %s", d, reason[d])
		}
	}
	return "", ""
}

// ErrNoRecovery is returned by Retry when no node failed.
var ErrNoRecovery = errors.New("task: nothing to recover")

// StatusSummary renders the outcome counts in a stable order.
func (r *Run) StatusSummary() string {
	counts := map[Status]int{}
	for _, o := range r.Outcomes {
		counts[o.Status]++
	}
	var parts []string
	for _, s := range []Status{StatusOK, StatusFailed, StatusBlocked, StatusSkipped} {
		if counts[s] > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", s, counts[s]))
		}
	}
	return strings.Join(parts, ",")
}
