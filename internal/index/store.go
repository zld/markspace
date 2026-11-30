package index

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"continuity/internal/fault"
)

// Store is the local, file-backed digest index. Writes are atomic: data is
// staged in a sibling temp file and renamed into place, so an interrupted
// run never leaves a half-written index.
type Store struct {
	path    string
	entries map[string]Result
}

const indexFileName = "continuity-index.json"

// OpenStore loads the index under dir, starting empty when none exists.
// The index is always kept inside the local working directory.
func OpenStore(dir string) (*Store, error) {
	path := filepath.Join(dir, indexFileName)
	s := &Store{path: path, entries: map[string]Result{}}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, fault.New(fault.KindCheckpoint, path, -1, "index", err)
	}
	if err := json.Unmarshal(data, &s.entries); err != nil {
		return nil, fault.New(fault.KindCheckpoint, path, -1, "index",
			fmt.Errorf("corrupt index: %w", err))
	}
	return s, nil
}

// Lookup returns the cached result for key and whether it matches d
// exactly. A present-but-changed asset reports false so the caller
// recomputes rather than reusing stale output.
func (s *Store) Lookup(d Digest) (Result, bool) {
	r, ok := s.entries[d.Key()]
	if !ok || !r.Digest.Equal(d) {
		return Result{}, false
	}
	return r, true
}

// Put stores a confirmed result, keyed by its digest path.
func (s *Store) Put(r Result) {
	s.entries[r.Digest.Key()] = r
}

// Len reports how many entries are currently held.
func (s *Store) Len() int { return len(s.entries) }

// Save atomically persists the index to its local path.
func (s *Store) Save() error {
	data, err := json.MarshalIndent(s.entries, "", "  ")
	if err != nil {
		return fault.New(fault.KindCheckpoint, s.path, -1, "index", err)
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fault.New(fault.KindCheckpoint, s.path, -1, "index", err)
	}
	tmp, err := os.CreateTemp(dir, ".index-*.tmp")
	if err != nil {
		return fault.New(fault.KindCheckpoint, s.path, -1, "index", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fault.New(fault.KindCheckpoint, s.path, -1, "index", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fault.New(fault.KindCheckpoint, s.path, -1, "index", err)
	}
	if err := tmp.Close(); err != nil {
		return fault.New(fault.KindCheckpoint, s.path, -1, "index", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fault.New(fault.KindCheckpoint, s.path, -1, "index", err)
	}
	return nil
}
