// Package cache implements a content-addressed store. A hit is only usable
// when the provenance (source identity, input digest, processing parameters)
// also matches; any mismatch rejects the entry and forces recomputation.
package cache

import (
	"encoding/json"
	"os"
	"path/filepath"

	"rtpregress/internal/fault"
)

// StageCache identifies cache-related faults.
const StageCache = "cache"

// Provenance records what produced a cached entry.
type Provenance struct {
	SourceID    string `json:"source_id"`
	InputDigest string `json:"input_digest"`
	Params      string `json:"params"`
}

// Store is a directory of content-addressed entries.
type Store struct {
	dir string
}

// NewStore creates (if needed) a store rooted at dir.
func NewStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fault.New(fault.CodeInternal, StageCache, dir, -1, "mkdir cache: %v", err)
	}
	return &Store{dir: dir}, nil
}

// Get returns the cached content for key only when the stored provenance
// matches exactly. Any mismatch is a miss, never a silent reuse.
func (s *Store) Get(key string, want Provenance) ([]byte, bool) {
	meta, err := os.ReadFile(s.metaPath(key))
	if err != nil {
		return nil, false
	}
	var prov Provenance
	if err := json.Unmarshal(meta, &prov); err != nil {
		return nil, false
	}
	if prov != want {
		return nil, false // provenance conflict: reject and recompute
	}
	data, err := os.ReadFile(s.dataPath(key))
	if err != nil {
		return nil, false
	}
	return data, true
}

// Put stores content under its content key with its provenance, atomically.
func (s *Store) Put(key string, data []byte, prov Provenance) error {
	meta, err := json.Marshal(prov)
	if err != nil {
		return fault.New(fault.CodeInternal, StageCache, s.dir, -1, "marshal provenance: %v", err)
	}
	if err := writeAtomic(s.dataPath(key), data); err != nil {
		return err
	}
	return writeAtomic(s.metaPath(key), meta)
}

func (s *Store) dataPath(key string) string { return filepath.Join(s.dir, key+".bin") }
func (s *Store) metaPath(key string) string { return filepath.Join(s.dir, key+".json") }

// writeAtomic writes via a temp file plus rename so a crash never leaves a
// half-written entry behind.
func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fault.New(fault.CodeInternal, StageCache, path, -1, "write: %v", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fault.New(fault.CodeInternal, StageCache, path, -1, "rename: %v", err)
	}
	return nil
}
