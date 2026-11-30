// Package index keeps a local, content-addressed record of verified results so
// repeated runs only recompute assets that actually changed.
package index

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Status values recorded in the index.
const (
	StatusVerified = "verified"
)

// Artifact is one produced file recorded with its digest.
type Artifact struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// Entry records one successfully verified asset for one parameter set.
type Entry struct {
	// Content is the media content digest. Container is the packaging digest.
	Content   string `json:"content"`
	Container string `json:"container"`

	// ParamsKey is a stable fingerprint of the planner parameters that shaped
	// the artifacts, so a different target bitrate does not silently reuse
	// results produced for another target.
	ParamsKey string `json:"params_key"`

	// TrackTiming maps track ID -> timing fingerprint at production time.
	TrackTiming map[uint32]string `json:"track_timing"`
	// TrackLayout maps track ID -> sample layout fingerprint.
	TrackLayout map[uint32]string `json:"track_layout"`

	// Dir is the artifact directory relative to the index root.
	Dir string `json:"dir"`
	// ManifestDigest is the SHA-256 of manifest.json.
	ManifestDigest string     `json:"manifest_digest"`
	Artifacts      []Artifact `json:"artifacts"`

	// InputPath is informational only; it is never used for lookup.
	InputPath string `json:"input_path,omitempty"`
	Status    string `json:"status"`
	UpdatedAt string `json:"updated_at"`
}

// Store is a JSON-backed local index rooted at a directory.
type Store struct {
	Root    string
	Entries []Entry
}

// Key identifies a reusable result: content plus planner parameters.
func Key(content, paramsKey string) string {
	sum := sha256.Sum256([]byte(content + "\x00" + paramsKey))
	return hex.EncodeToString(sum[:16])
}

// Open loads (or initializes) the index under root.
func Open(root string) (*Store, error) {
	s := &Store{Root: root}
	path := s.path()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var file struct {
		Version int     `json:"version"`
		Entries []Entry `json:"entries"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("index corrupt: %w", err)
	}
	if file.Version != 1 {
		return nil, fmt.Errorf("index version %d unsupported", file.Version)
	}
	s.Entries = file.Entries
	return s, nil
}

func (s *Store) path() string { return filepath.Join(s.Root, "index.json") }

// Find returns the verified entry matching content and params, if any. Only a
// verified entry is ever a reuse candidate.
func (s *Store) Find(content, paramsKey string) *Entry {
	for i := range s.Entries {
		e := &s.Entries[i]
		if e.Content == content && e.ParamsKey == paramsKey && e.Status == StatusVerified {
			return e
		}
	}
	return nil
}

// FindByContent returns every verified entry for a content digest, newest
// first. Used by `verify`, which receives only an input path.
func (s *Store) FindByContent(content string) []*Entry {
	var out []*Entry
	for i := range s.Entries {
		if s.Entries[i].Content == content && s.Entries[i].Status == StatusVerified {
			out = append(out, &s.Entries[i])
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	return out
}

// Upsert inserts or replaces the entry with the same content and params, then
// persists atomically. Only verified entries may be recorded.
func (s *Store) Upsert(e Entry) error {
	if e.Status != StatusVerified {
		return errors.New("index: refusing to record non-verified entry")
	}
	if e.Content == "" || e.ParamsKey == "" {
		return errors.New("index: entry missing content or params key")
	}
	e.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	replaced := false
	for i := range s.Entries {
		if s.Entries[i].Content == e.Content && s.Entries[i].ParamsKey == e.ParamsKey {
			s.Entries[i] = e
			replaced = true
			break
		}
	}
	if !replaced {
		s.Entries = append(s.Entries, e)
	}
	return s.save()
}

// Remove deletes any entry for content+params, used when a verified artifact
// is later found stale.
func (s *Store) Remove(content, paramsKey string) error {
	out := s.Entries[:0]
	for _, e := range s.Entries {
		if e.Content == content && e.ParamsKey == paramsKey {
			continue
		}
		out = append(out, e)
	}
	s.Entries = out
	return s.save()
}

func (s *Store) save() error {
	if err := os.MkdirAll(s.Root, 0o755); err != nil {
		return err
	}
	sort.SliceStable(s.Entries, func(i, j int) bool {
		if s.Entries[i].Content == s.Entries[j].Content {
			return s.Entries[i].ParamsKey < s.Entries[j].ParamsKey
		}
		return s.Entries[i].Content < s.Entries[j].Content
	})
	file := struct {
		Version int     `json:"version"`
		Entries []Entry `json:"entries"`
	}{Version: 1, Entries: s.Entries}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(s.Root, "index-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.path())
}

// ArtifactsIntact reports whether every recorded artifact still exists with
// the recorded digest. A missing or altered file invalidates reuse.
func (s *Store) ArtifactsIntact(e *Entry) bool {
	if e == nil {
		return false
	}
	for _, a := range e.Artifacts {
		p := filepath.Join(s.Root, e.Dir, a.Name)
		sum, n, err := fileDigest(p)
		if err != nil || n != a.Bytes || sum != a.SHA256 {
			return false
		}
	}
	return true
}

func fileDigest(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
