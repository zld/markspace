package stream

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// State is the lifecycle position of a run.
type State string

const (
	StateIndexed   State = "indexed"
	StatePlanned   State = "planned"
	StateStreaming State = "streaming"
	StateCommitted State = "committed"
)

// Checkpoint records the last fully written sample position so a resumed run
// continues from the next sample and never rewrites a completed one.
type Checkpoint struct {
	Version      int         `json:"version"`
	State        State       `json:"state"`
	ConfigDigest string      `json:"config_digest"`
	IndexDigest  string      `json:"index_digest"`
	LastSample   int         `json:"last_sample"` // global sequence, -1 before any
	TrackPos     map[int]int `json:"track_pos"`   // track -> next sample index
	Hashes       []string    `json:"hashes"`
}

const checkpointFile = "checkpoint.json"

func checkpointPath(dir string) string { return filepath.Join(dir, checkpointFile) }

// LoadCheckpoint returns the stored checkpoint, or a fresh indexed one.
func LoadCheckpoint(dir string) (*Checkpoint, error) {
	blob, err := os.ReadFile(checkpointPath(dir))
	if err != nil {
		if os.IsNotExist(err) {
			return &Checkpoint{Version: 1, State: StateIndexed, LastSample: -1, TrackPos: map[int]int{}}, nil
		}
		return nil, fmt.Errorf("stream: read checkpoint: %w", err)
	}
	var cp Checkpoint
	if err := json.Unmarshal(blob, &cp); err != nil {
		return nil, fmt.Errorf("stream: parse checkpoint: %w", err)
	}
	if cp.TrackPos == nil {
		cp.TrackPos = map[int]int{}
	}
	return &cp, nil
}

// Save writes the checkpoint atomically.
func (c *Checkpoint) Save(dir string) error {
	blob, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("stream: marshal checkpoint: %w", err)
	}
	blob = append(blob, '\n')
	tmp := checkpointPath(dir) + ".tmp"
	if err := os.WriteFile(tmp, blob, 0o644); err != nil {
		return fmt.Errorf("stream: write checkpoint: %w", err)
	}
	if err := os.Rename(tmp, checkpointPath(dir)); err != nil {
		return fmt.Errorf("stream: commit checkpoint: %w", err)
	}
	return nil
}
