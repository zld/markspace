// Package scheduler executes a planned DAG node by node with bounded
// retries. Every task is keyed by its content identity so retries are
// idempotent and never produce duplicate outputs. A failed node is never
// marked complete; dependents are skipped with the first blocking dependency
// reported explicitly.
package scheduler

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"

	"relayctl/internal/checkpoint"
	"relayctl/internal/fault"
	"relayctl/internal/pack"
	"relayctl/internal/plan"
)

// Executor renders the deterministic payload for one node. Implementations
// must be pure: identical (taskKey, attempts, input) yields identical bytes.
type Executor interface {
	Execute(taskKey string, attempts int, inputDigest string) ([]byte, []pack.Segment, error)
}

// Config controls retry behavior.
type Config struct {
	MaxAttempts int
	// FailNext, when non-nil, forces the named node to fail on every attempt
	// so its retries exhaust while earlier nodes remain checkpointed.
	FailNext map[string]bool
}

// Result summarizes one node's execution.
type Result struct {
	NodeKey    string
	TaskKey    string
	Reused     bool
	Attempts   int
	Asset      *pack.Asset
	BlockedBy  string
	Failed     bool
}

// Run executes every node of the DAG in topological order. Reusable
// checkpoint entries are skipped; everything else runs through the executor
// and records its output asset.
func Run(d *plan.DAG, cp *checkpoint.Checkpoint, exec Executor, cfg Config) ([]Result, error) {
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 3
	}
	done := map[string]bool{}
	results := make([]Result, 0, len(d.Order))
	var firstErr error
	for _, key := range d.Order {
		node := d.Nodes[key]
		taskKey := TaskKey(node)
		inputDigest := InputDigest(node)

		// Reuse path: exact task+input match from a previous interrupted run.
		if cp.Reusable(key, taskKey, inputDigest) {
			done[key] = true
			ns := cp.State.Completed[key]
			results = append(results, Result{
				NodeKey: key, TaskKey: taskKey, Reused: true,
				Asset: &pack.Asset{Path: ns.OutputPath, SHA256: ns.OutputSum},
			})
			continue
		}
		// Dependency gate: never start a node whose deps did not complete.
		// The first unsatisfied dependency is reported for diagnostics.
		if blocker := d.FirstBlocker(key, done); blocker != "" {
			results = append(results, Result{
				NodeKey: key, TaskKey: taskKey, BlockedBy: blocker, Failed: true,
			})
			continue
		}

		res, err := runNode(node, taskKey, inputDigest, cp, exec, cfg)
		if err != nil {
			_ = cp.MarkFailed(key)
			if firstErr == nil {
				firstErr = err
			}
			results = append(results, Result{NodeKey: key, TaskKey: taskKey, Failed: true})
			continue
		}
		done[key] = true
		results = append(results, res)
	}
	return results, firstErr
}

func runNode(node *plan.Node, taskKey, inputDigest string, cp *checkpoint.Checkpoint,
	exec Executor, cfg Config) (Result, error) {
	var lastErr error
	for attempt := 1; attempt <= cfg.MaxAttempts; attempt++ {
		// First-attempt injection lets a demo interrupt the run after some
		// nodes have already been durably checkpointed.
		if cfg.FailNext[node.Key] {
			lastErr = fault.New(fault.CodeTaskFailed, "injected interruption at %s", node.Key)
			continue
		}
		payload, segments, err := exec.Execute(taskKey, attempt, inputDigest)
		if err != nil {
			lastErr = err
			continue
		}
		asset, err := pack.Write(assetDir(cp), pack.Request{
			NodeKey:     node.Key,
			TaskKey:     taskKey,
			Attempts:    attempt,
			InputDigest: inputDigest,
			Segments:    segments,
			Payload:     payload,
			Params:      map[string]string{"variant": node.Selected.Name},
		})
		if err != nil {
			return Result{}, err
		}
		if err := cp.MarkCompleted(checkpoint.NodeState{
			NodeKey: node.Key, TaskKey: taskKey, InputDigest: inputDigest,
			OutputPath: asset.Path, OutputSum: asset.SHA256, Attempts: attempt,
		}); err != nil {
			return Result{}, err
		}
		return Result{NodeKey: node.Key, TaskKey: taskKey, Attempts: attempt, Asset: asset}, nil
	}
	return Result{}, fault.As(lastErr).At(fault.Location{Component: "scheduler", Box: node.Key})
}

// TaskKey derives a stable content identity from the node and its selected
// variant. Dependency task keys fold in so an upstream change moves the key.
func TaskKey(n *plan.Node) string {
	h := sha256.New()
	h.Write([]byte(n.Kind))
	h.Write([]byte{0})
	h.Write([]byte(n.Key))
	h.Write([]byte{0})
	h.Write([]byte(n.Selected.Name))
	deps := append([]string(nil), n.DependsOn...)
	sort.Strings(deps)
	for _, dep := range deps {
		h.Write([]byte(dep))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// InputDigest folds the node's input asset keys into one digest string.
func InputDigest(n *plan.Node) string {
	ins := append([]string(nil), n.Inputs...)
	sort.Strings(ins)
	h := sha256.New()
	for _, in := range ins {
		h.Write([]byte(in))
		h.Write([]byte{0})
	}
	if len(ins) == 0 {
		h.Write([]byte(n.Kind))
		h.Write([]byte{0})
		h.Write([]byte(n.Key))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// assetDir places outputs next to the checkpoint file under ./assets.
func assetDir(cp *checkpoint.Checkpoint) string {
	return cp.AssetDir()
}
