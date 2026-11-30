package index

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"relayctl/internal/fault"
)

// Entry is one indexed input record, keyed by its source-relative path.
type Entry struct {
	Fingerprint Fingerprint `json:"fingerprint"`
	AssetKey    string      `json:"asset_key"`
	SizeBytes   int64       `json:"size_bytes"`
	UpdatedAt   string      `json:"updated_at"` // deterministic logical label, not wall time
}

// Store is the on-disk content index. Writes go through a temp file and an
// atomic rename so a crash never leaves a half-written index behind.
type Store struct {
	path string
	data map[string]Entry
}

// Open loads the index at path, starting empty when the file does not exist.
func Open(path string) (*Store, error) {
	s := &Store{path: path, data: map[string]Entry{}}
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &s.data); err != nil {
			return nil, fault.New(fault.CodeIO, "index %s unreadable: %v", path, err)
		}
	case errors.Is(err, os.ErrNotExist):
		// Empty store is valid; lookups report MISSING_INDEX explicitly.
	default:
		return nil, fault.As(err).At(fault.Location{Component: "index"})
	}
	return s, nil
}

// Lookup returns the recorded entry for a path.
func (s *Store) Lookup(path string) (Entry, error) {
	e, ok := s.data[path]
	if !ok {
		return Entry{}, fault.New(fault.CodeMissingIndex,
			"no index entry for %q", path).
			At(fault.Location{Component: "index"})
	}
	return e, nil
}

// Has reports whether a path is indexed.
func (s *Store) Has(path string) bool {
	_, ok := s.data[path]
	return ok
}

// Upsert inserts or replaces an entry and persists atomically.
func (s *Store) Upsert(e Entry) error {
	s.data[e.Fingerprint.Path] = e
	return s.flush()
}

// Delete removes an entry, persisting the change. Missing entries are a no-op.
func (s *Store) Delete(path string) error {
	if _, ok := s.data[path]; !ok {
		return nil
	}
	delete(s.data, path)
	return s.flush()
}

// Changed reports whether an incoming fingerprint differs from the stored one.
// A missing index counts as changed so callers compute the asset once.
func (s *Store) Changed(f Fingerprint) (bool, error) {
	e, err := s.Lookup(f.Path)
	if err != nil {
		if fault.Is(err, fault.CodeMissingIndex) {
			return true, nil
		}
		return false, err
	}
	return e.Fingerprint != f, nil
}

// Entries returns a snapshot of all stored entries, sorted by path.
func (s *Store) Entries() []Entry {
	out := make([]Entry, 0, len(s.data))
	for _, e := range s.data {
		out = append(out, e)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j-1].Fingerprint.Path > out[j].Fingerprint.Path; j-- {
			out[j-1], out[j] = out[j], out[j-1]
		}
	}
	return out
}

func (s *Store) flush() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return fault.As(err).At(fault.Location{Component: "index"})
	}
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return fault.As(err).At(fault.Location{Component: "index"})
	}
	tmp := fmt.Sprintf("%s.tmp-%d", s.path, os.Getpid())
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return fault.As(err).At(fault.Location{Component: "index"})
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return fault.As(err).At(fault.Location{Component: "index"})
	}
	return nil
}
