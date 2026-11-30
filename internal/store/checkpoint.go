// Package store persists task checkpoints and artifacts. All writes are
// atomic (temporary file plus rename) so a crash never leaves partial
// state. Artifacts are addressed by task input digest and rules version.
package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"mediarepair/internal/model"
)

// MaxStateFileSize bounds a single state or artifact file (bytes).
const MaxStateFileSize = 16 << 20

// Store is a rooted state directory.
type Store struct {
	dir string
}

// Open creates the state directory if needed.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return &Store{dir: dir}, nil
}

// Digest returns the hex SHA-256 of the concatenated inputs.
func Digest(parts ...[]byte) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write(p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// TaskID derives the task identity from the input digest and rules
// version; artifacts are addressed under it.
func TaskID(inputDigest, rulesVersion string) string {
	return Digest([]byte(inputDigest), []byte{0}, []byte(rulesVersion))[:24]
}

// TaskDir returns the directory for a task, creating it.
func (s *Store) TaskDir(taskID string) (string, error) {
	d := filepath.Join(s.dir, "task-"+taskID)
	if err := os.MkdirAll(d, 0o755); err != nil {
		return "", err
	}
	return d, nil
}

// WriteAtomic writes data to path via a temporary file and rename.
func WriteAtomic(path string, data []byte) error {
	if len(data) > MaxStateFileSize {
		return &model.Error{Stage: model.StageCommit, File: path,
			Reason: fmt.Sprintf("state file exceeds %d bytes", MaxStateFileSize)}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// SaveJSON atomically persists v as JSON at path.
func SaveJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return WriteAtomic(path, data)
}

// LoadJSON reads path into v. Missing files return os.ErrNotExist.
func LoadJSON(path string, v any) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Size() > MaxStateFileSize {
		return &model.Error{Stage: model.StageParse, File: path,
			Reason: fmt.Sprintf("state file exceeds %d bytes", MaxStateFileSize)}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}
