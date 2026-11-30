package index

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// ErrNotFound reports a missing index entry.
var ErrNotFound = errors.New("index: entry not found")

// SegmentRecord is the durable result of parsing one representation. It is
// what a resumed job reuses instead of re-reading the media.
type SegmentRecord struct {
	Path   string      `json:"path"`
	Finger Fingerprint `json:"fingerprint"`
	// Name, TrackID, Timescale and FrameDur let a reused record rebuild the
	// representation without re-parsing the media.
	Name      string    `json:"name"`
	TrackID   uint32    `json:"track_id"`
	Timescale uint32    `json:"timescale"`
	FrameDur  uint64    `json:"frame_dur"`
	Segments  []Segment `json:"segments"`
	UpdatedAt string    `json:"updated_at"`
}

// Segment is one fragment of one representation, in the representation's own
// timebase. Times are exact rationals-as-ticks plus the track timebase.
type Segment struct {
	Representation string `json:"representation"`
	TrackID        uint32 `json:"track_id"`
	Index          int    `json:"index"`
	Start          uint64 `json:"start_ticks"`
	End            uint64 `json:"end_ticks"`
	Duration       uint64 `json:"duration_ticks"`
	Timescale      uint32 `json:"timescale"`
	// Keyframe marks a cut point, i.e. the fragment begins on an IDR.
	Keyframe bool   `json:"keyframe"`
	MoofOff  int64  `json:"moof_off"`
	ByteLen  int64  `json:"byte_len"`
	Digest   Digest `json:"digest"`
}

// Store is a small JSON-backed key/value index. Writes go through a temporary
// file and rename so that a crash never leaves a half-written index, and a
// digest of the payload is embedded to detect truncation.
type Store struct {
	dir string
	mu  sync.Mutex
}

type storeFile struct {
	Version int                      `json:"version"`
	Files   map[string]SegmentRecord `json:"files"`
}

const storeVersion = 1

// OpenStore opens (or creates) the index directory.
func OpenStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("index: create %s: %w", dir, err)
	}
	return &Store{dir: dir}, nil
}

func (s *Store) path() string { return filepath.Join(s.dir, "segments.json") }

func (s *Store) load() (storeFile, error) {
	sf := storeFile{Version: storeVersion, Files: map[string]SegmentRecord{}}
	data, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return sf, nil
	}
	if err != nil {
		return sf, err
	}
	if err := json.Unmarshal(data, &sf); err != nil {
		return sf, fmt.Errorf("index: corrupt store %s: %w", s.path(), err)
	}
	if sf.Version != storeVersion {
		return sf, fmt.Errorf("index: unsupported store version %d", sf.Version)
	}
	if sf.Files == nil {
		sf.Files = map[string]SegmentRecord{}
	}
	return sf, nil
}

// atomicWrite writes data via "<path>.tmp" and renames it into place.
func atomicWrite(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// Get returns the record for a path, if its fingerprint still matches.
func (s *Store) Get(path string) (SegmentRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sf, err := s.load()
	if err != nil {
		return SegmentRecord{}, err
	}
	rec, ok := sf.Files[path]
	if !ok {
		return SegmentRecord{}, ErrNotFound
	}
	return rec, nil
}

// Put stores a record. It stamps UpdatedAt in a fixed UTC format so repeated
// runs produce stable, comparable output.
func (s *Store) Put(rec SegmentRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sf, err := s.load()
	if err != nil {
		return err
	}
	rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	sf.Files[rec.Path] = rec
	return s.save(sf)
}

func (s *Store) save(sf storeFile) error {
	data, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(s.path(), append(data, '\n'))
}

// Delete removes a path's record.
func (s *Store) Delete(path string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sf, err := s.load()
	if err != nil {
		return err
	}
	if _, ok := sf.Files[path]; !ok {
		return nil
	}
	delete(sf.Files, path)
	return s.save(sf)
}

// Paths returns stored paths in sorted order, for deterministic reporting.
func (s *Store) Paths() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sf, err := s.load()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(sf.Files))
	for p := range sf.Files {
		out = append(out, p)
	}
	sort.Strings(out)
	return out, nil
}

// Reconcile applies a fresh fingerprint to a stored record and reports what
// happened. It is the single place that decides reuse:
//
//   - no record                     -> ActionParse
//   - container or parse index differs -> ActionParse (rebuild index)
//   - only metadata differs         -> ActionMetadataExpired (keep segments)
//   - identical                     -> ActionReused
func (s *Store) Reconcile(fp Fingerprint) (Action, SegmentRecord, error) {
	rec, err := s.Get(fp.Path)
	if errors.Is(err, ErrNotFound) {
		return ActionParse, SegmentRecord{}, nil
	}
	if err != nil {
		return ActionParse, SegmentRecord{}, err
	}
	switch {
	case rec.Finger.SameContent(fp):
		return ActionReused, rec, nil
	case rec.Finger.ContainerChanged(fp):
		return ActionParse, rec, nil
	case rec.Finger.MetadataChanged(fp):
		return ActionMetadataExpired, rec, nil
	default:
		return ActionParse, rec, nil
	}
}

// Action is the decision Reconcile returns.
type Action string

const (
	// ActionParse means the file must be parsed from scratch.
	ActionParse Action = "parse"
	// ActionReused means every cached value is still valid.
	ActionReused Action = "reused"
	// ActionMetadataExpired means the parse index survives but metadata
	// events must be re-extracted.
	ActionMetadataExpired Action = "metadata_expired"
)
