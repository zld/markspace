// Package checkpoint persists per-stage checkpoints atomically so an
// interrupted run can resume from the last verified stage.
package checkpoint

import (
	"encoding/json"
	"os"
	"path/filepath"

	"rtpregress/internal/fault"
)

// StageCheckpoint is the durable record of one completed stage.
type StageCheckpoint struct {
	Stage        string `json:"stage"`
	Version      int    `json:"version"`       // stage implementation version
	Seq          int    `json:"seq"`           // position in the stage order
	InputSHA256  string `json:"input_sha256"`  // digest of the stage inputs
	OutputSHA256 string `json:"output_sha256"` // digest of the stage output blob
}

// Store keeps one checkpoint plus its output blob per stage.
type Store struct {
	dir string
}

// NewStore creates (if needed) a checkpoint store rooted at dir.
func NewStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fault.New(fault.CodeInternal, "checkpoint", dir, -1, "mkdir: %v", err)
	}
	return &Store{dir: dir}, nil
}

// Save atomically records a completed stage and its output blob.
func (s *Store) Save(cp StageCheckpoint, output []byte) error {
	meta, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return fault.New(fault.CodeInternal, "checkpoint", s.dir, -1, "marshal: %v", err)
	}
	if err := writeAtomic(s.blobPath(cp.Stage), output); err != nil {
		return err
	}
	return writeAtomic(s.metaPath(cp.Stage), meta)
}

// Load returns the checkpoint and output blob for stage, or nil when absent.
func (s *Store) Load(stage string) (*StageCheckpoint, []byte, error) {
	meta, err := os.ReadFile(s.metaPath(stage))
	if os.IsNotExist(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fault.New(fault.CodeCheckpoint, "checkpoint", s.dir, -1, "read: %v", err)
	}
	var cp StageCheckpoint
	if err := json.Unmarshal(meta, &cp); err != nil {
		return nil, nil, fault.New(fault.CodeCheckpoint, "checkpoint", s.metaPath(stage), 0,
			"corrupt checkpoint: %v", err)
	}
	blob, err := os.ReadFile(s.blobPath(stage))
	if err != nil {
		return nil, nil, fault.New(fault.CodeCheckpoint, "checkpoint", s.blobPath(stage), 0,
			"checkpoint output missing: %v", err)
	}
	return &cp, blob, nil
}

// Usable reports whether a checkpoint may be reused for the given input
// digest and stage version.
func Usable(cp *StageCheckpoint, inputDigest string, version int) bool {
	return cp != nil && cp.InputSHA256 == inputDigest && cp.Version == version
}

// Clear removes all checkpoints (fresh run without --resume).
func (s *Store) Clear() error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return fault.New(fault.CodeInternal, "checkpoint", s.dir, -1, "readdir: %v", err)
	}
	for _, e := range entries {
		if err := os.Remove(filepath.Join(s.dir, e.Name())); err != nil {
			return fault.New(fault.CodeInternal, "checkpoint", s.dir, -1, "clear: %v", err)
		}
	}
	return nil
}

func (s *Store) metaPath(stage string) string { return filepath.Join(s.dir, stage+".json") }
func (s *Store) blobPath(stage string) string { return filepath.Join(s.dir, stage+".out") }

func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fault.New(fault.CodeInternal, "checkpoint", path, -1, "write: %v", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fault.New(fault.CodeInternal, "checkpoint", path, -1, "rename: %v", err)
	}
	return nil
}
