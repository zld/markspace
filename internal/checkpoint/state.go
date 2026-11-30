// Package checkpoint persists per-asset processing state so an interrupted
// run can resume without altering already confirmed results. The state
// machine is strict: an asset is written as "pending" before its transform
// runs and only flipped to "done" after its output has been committed.
// A crash therefore leaves pending entries that are safely retried and
// done entries that are always skipped.
package checkpoint

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"continuity/internal/fault"
)

// Status is the lifecycle state of one asset.
type Status string

const (
	StatusPending Status = "pending"
	StatusDone    Status = "done"
	StatusFailed  Status = "failed"
)

// AssetState records one asset's checkpoint position.
type AssetState struct {
	Status     Status `json:"status"`
	DigestHash string `json:"digest_hash"`
	OutputPath string `json:"output_path,omitempty"`
}

// State is the full resumable checkpoint for a run.
type State struct {
	RunID   string                `json:"run_id"`
	Assets  map[string]AssetState `json:"assets"`
	path    string
}

const fileName = "continuity-checkpoint.json"

// Open loads the checkpoint under dir, or returns an empty one for a
// fresh run. A corrupt checkpoint is reported rather than silently reset,
// because losing it would risk re-running confirmed assets.
func Open(dir, runID string) (*State, error) {
	path := filepath.Join(dir, fileName)
	st := &State{RunID: runID, Assets: map[string]AssetState{}, path: path}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return st, nil
		}
		return nil, fault.New(fault.KindCheckpoint, path, -1, "checkpoint", err)
	}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, fault.New(fault.KindCheckpoint, path, -1, "checkpoint",
			fmt.Errorf("corrupt checkpoint: %w", err))
	}
	if st.RunID != runID {
		// a different run starts clean, but the old file is replaced on save
		st.RunID = runID
		st.Assets = map[string]AssetState{}
	}
	return st, nil
}

// MarkPending records that key is about to be transformed. This is the
// "write checkpoint before transform" step; the caller persists after it.
func (s *State) MarkPending(key, digestHash, outputPath string) {
	s.Assets[key] = AssetState{
		Status:     StatusPending,
		DigestHash: digestHash,
		OutputPath: outputPath,
	}
}

// MarkDone flips a pending asset to done only after its output commit.
func (s *State) MarkDone(key string) error {
	a, ok := s.Assets[key]
	if !ok {
		return fault.New(fault.KindCheckpoint, s.path, -1, "checkpoint",
			fmt.Errorf("asset %q was never marked pending", key))
	}
	a.Status = StatusDone
	s.Assets[key] = a
	return nil
}

// MarkFailed records a terminal processing failure while preserving the
// already-completed states around it.
func (s *State) MarkFailed(key string) {
	if a, ok := s.Assets[key]; ok {
		a.Status = StatusFailed
		s.Assets[key] = a
	}
}

// IsDone reports whether key has already been confirmed in this run.
func (s *State) IsDone(key string) bool {
	return s.Assets[key].Status == StatusDone
}

// PendingKeys returns assets not yet confirmed, in deterministic order is
// the caller's responsibility; this is a membership helper.
func (s *State) IsPending(key string) bool {
	return s.Assets[key].Status == StatusPending
}

// Counts returns done/pending/failed totals for run reporting.
func (s *State) Counts() (done, pending, failed int) {
	for _, a := range s.Assets {
		switch a.Status {
		case StatusDone:
			done++
		case StatusFailed:
			failed++
		default:
			pending++
		}
	}
	return
}

// Save atomically writes the checkpoint via a staged rename.
func (s *State) Save() error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fault.New(fault.KindCheckpoint, s.path, -1, "checkpoint", err)
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fault.New(fault.KindCheckpoint, s.path, -1, "checkpoint", err)
	}
	tmp, err := os.CreateTemp(dir, ".checkpoint-*.tmp")
	if err != nil {
		return fault.New(fault.KindCheckpoint, s.path, -1, "checkpoint", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fault.New(fault.KindCheckpoint, s.path, -1, "checkpoint", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fault.New(fault.KindCheckpoint, s.path, -1, "checkpoint", err)
	}
	if err := tmp.Close(); err != nil {
		return fault.New(fault.KindCheckpoint, s.path, -1, "checkpoint", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fault.New(fault.KindCheckpoint, s.path, -1, "checkpoint", err)
	}
	return nil
}
