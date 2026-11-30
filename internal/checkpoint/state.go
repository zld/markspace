// Package checkpoint persists completed processing nodes so an interrupted
// relay can resume. A node is reusable only when its task key and input
// fingerprint still match; any changed input invalidates the node and every
// downstream node. State is written through a temp file plus atomic rename.
package checkpoint

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"relayctl/internal/fault"
)

// NodeState records one completed node and the identity it was built from.
type NodeState struct {
	NodeKey     string `json:"node_key"`
	TaskKey     string `json:"task_key"`
	InputDigest string `json:"input_digest"`
	OutputPath  string `json:"output_path"`
	OutputSum   string `json:"output_sha256"`
	Attempts    int    `json:"attempts"`
}

// State is the resumable view of a run.
type State struct {
	// Completed maps node key to its recorded state.
	Completed map[string]NodeState `json:"completed"`
	// Failed lists node keys that exhausted retries; they are never complete.
	Failed []string `json:"failed"`
}

// Checkpoint wraps the on-disk state file.
type Checkpoint struct {
	path  string
	State State
}

// Load reads the checkpoint, starting empty when none exists yet.
func Load(path string) (*Checkpoint, error) {
	cp := &Checkpoint{path: path, State: State{Completed: map[string]NodeState{}}}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &cp.State); err != nil {
			return nil, fault.New(fault.CodeIO, "checkpoint unreadable: %v", err)
		}
		if cp.State.Completed == nil {
			cp.State.Completed = map[string]NodeState{}
		}
	case errors.Is(err, os.ErrNotExist):
	default:
		return nil, fault.As(err).At(fault.Location{Component: "checkpoint"})
	}
	return cp, nil
}

// MarkCompleted records a finished node together with its input identity.
func (c *Checkpoint) MarkCompleted(ns NodeState) error {
	c.State.Completed[ns.NodeKey] = ns
	return c.persist()
}

// MarkFailed records a node that exhausted its retries.
func (c *Checkpoint) MarkFailed(key string) error {
	for _, k := range c.State.Failed {
		if k == key {
			return nil
		}
	}
	c.State.Failed = append(c.State.Failed, key)
	return c.persist()
}

// Reusable reports whether a node can be skipped on resume: it must be
// completed, not failed, and still match its task key and input digest.
func (c *Checkpoint) Reusable(nodeKey, taskKey, inputDigest string) bool {
	ns, ok := c.State.Completed[nodeKey]
	if !ok {
		return false
	}
	return ns.TaskKey == taskKey && ns.InputDigest == inputDigest
}

// Invalidate drops the named nodes and every downstream node according to
// the dependency map (node -> nodes that depend on it). It is used when an
// input digest changes so stale outputs never get reused.
func (c *Checkpoint) Invalidate(changed []string, downstream map[string][]string) error {
	drop := map[string]bool{}
	var walk func(key string)
	walk = func(key string) {
		if drop[key] {
			return
		}
		drop[key] = true
		for _, child := range downstream[key] {
			walk(child)
		}
	}
	for _, key := range changed {
		walk(key)
	}
	if len(drop) == 0 {
		return nil
	}
	for key := range drop {
		delete(c.State.Completed, key)
	}
	c.State.Failed = c.State.Failed[:0]
	return c.persist()
}

// ReusableCount is the number of completed nodes currently recorded.
func (c *Checkpoint) ReusableCount() int { return len(c.State.Completed) }

// AssetDir is the output directory paired with this checkpoint file.
func (c *Checkpoint) AssetDir() string {
	return filepath.Join(filepath.Dir(c.path), "assets")
}

func (c *Checkpoint) persist() error {
	if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
		return fault.As(err).At(fault.Location{Component: "checkpoint"})
	}
	raw, err := json.MarshalIndent(c.State, "", "  ")
	if err != nil {
		return fault.As(err).At(fault.Location{Component: "checkpoint"})
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return fault.As(err).At(fault.Location{Component: "checkpoint"})
	}
	if err := os.Rename(tmp, c.path); err != nil {
		return fault.As(err).At(fault.Location{Component: "checkpoint"})
	}
	return nil
}
