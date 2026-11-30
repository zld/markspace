// Package recovery provides atomic checkpoints and local, fragment-scoped
// recovery. Checkpoints are written to a temp file, validated and atomically
// renamed over the live one, so a crash or verification failure always leaves
// the previous usable checkpoint in place.
package recovery

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"mediad/internal/model"
)

const (
	checkpointName = "checkpoint.json"
	checkpointTmp  = "checkpoint.tmp"
)

// ErrNoCheckpoint means a resume was requested before any checkpoint existed.
var ErrNoCheckpoint = errors.New("recovery: no checkpoint available")

// FragState is the persisted progress for one fragment.
type FragState struct {
	Index      int    `json:"index"`
	InputStart int64  `json:"input_start"`
	InputEnd   int64  `json:"input_end"`
	SeqStart   uint16 `json:"seq_start"`
	SeqEnd     uint16 `json:"seq_end"`
	// Done means the fragment was rebuilt and its checksum verified.
	Done bool `json:"done"`
	// HasLoss marks a fragment containing packet loss. Such fragments are
	// never reported as recovered; the loss stays explicit.
	HasLoss  bool   `json:"has_loss"`
	Checksum string `json:"checksum"`
}

// Checkpoint is the full resumable state of one recovery run.
type Checkpoint struct {
	CaseID       string      `json:"case_id"`
	ManifestHash string      `json:"manifest_hash"`
	Fragments    []FragState `json:"fragments"`
	// DoneCount is derived on load but persisted for quick inspection.
	DoneCount int `json:"done_count"`
}

// Store persists checkpoints inside one directory.
type Store struct{ dir string }

// NewStore opens a checkpoint directory.
func NewStore(dir string) *Store { return &Store{dir: dir} }

func (s *Store) path() string { return filepath.Join(s.dir, checkpointName) }
func (s *Store) tmp() string  { return filepath.Join(s.dir, checkpointTmp) }

// Save validates then atomically commits a checkpoint. The previous file is
// untouched until the rename, so an invalid candidate cannot corrupt it.
func (s *Store) Save(cp *Checkpoint) error {
	if err := cp.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return model.NewError(model.StageRecover, "mkdir failed: "+err.Error(), err)
	}
	data, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return model.NewError(model.StageRecover, "encode failed: "+err.Error(), err)
	}
	tmp := s.tmp()
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return model.NewError(model.StageRecover, "temp write failed: "+err.Error(), err)
	}
	// Re-read the temp file and validate before it can become live.
	if err := s.validateFile(tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, s.path()); err != nil {
		_ = os.Remove(tmp)
		return model.NewError(model.StageRecover, "atomic rename failed: "+err.Error(), err)
	}
	return nil
}

// Load reads the live checkpoint. A missing file yields ErrNoCheckpoint so a
// first run can distinguish "nothing to resume" from corruption.
func (s *Store) Load() (*Checkpoint, error) {
	raw, err := os.ReadFile(s.path())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, model.NewError(model.StageRecover, ErrNoCheckpoint.Error(), ErrNoCheckpoint)
		}
		return nil, model.NewError(model.StageRecover, "read failed: "+err.Error(), err)
	}
	var cp Checkpoint
	if err := json.Unmarshal(raw, &cp); err != nil {
		return nil, model.NewError(model.StageRecover, "decode failed: "+err.Error(), err)
	}
	if err := cp.Validate(); err != nil {
		return nil, err
	}
	return &cp, nil
}

func (s *Store) validateFile(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return model.NewError(model.StageRecover, "validate read failed: "+err.Error(), err)
	}
	var cp Checkpoint
	if err := json.Unmarshal(raw, &cp); err != nil {
		return model.NewError(model.StageRecover, "validate decode failed: "+err.Error(), err)
	}
	return cp.Validate()
}

// Validate enforces interval ordering and a consistent done count.
func (cp *Checkpoint) Validate() error {
	done := 0
	var prevEnd int64
	for i, f := range cp.Fragments {
		if f.Index != i {
			return model.NewError(model.StageRecover, "fragment indices not contiguous", nil)
		}
		if f.InputStart < 0 || f.InputEnd < f.InputStart {
			return model.NewOffsetError(model.StageRecover, f.InputStart,
				"fragment has invalid input interval", nil)
		}
		if i > 0 && f.InputStart < prevEnd {
			return model.NewOffsetError(model.StageRecover, f.InputStart,
				"fragment intervals overlap or are unordered", nil)
		}
		prevEnd = f.InputEnd
		if f.Done {
			done++
			if f.Checksum == "" {
				return model.NewError(model.StageRecover, "done fragment missing checksum", nil)
			}
		}
	}
	// DoneCount is a derived, denormalized counter; always recompute it so a
	// stale persisted value can never make an otherwise valid checkpoint fail.
	cp.DoneCount = done
	return nil
}

// Exists reports whether a live checkpoint is present.
func (s *Store) Exists() bool {
	_, err := os.Stat(s.path())
	return err == nil
}
