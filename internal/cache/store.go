// Package cache is a content-addressed, source-verified artifact store.
// Every entry records the digest of the provenance it was derived from, so a
// hit is only accepted when the caller's source still matches. This is what
// prevents a re-wrapped or replaced file from silently reusing stale data.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"archivectl/internal/clock"
)

// Entry describes one cached artifact.
type Entry struct {
	Key        string `json:"key"`
	Namespace  string `json:"namespace"`
	SourcePath string `json:"source_path"`
	SourceHash string `json:"source_hash"`
	Digest     string `json:"digest"`
	Processor  string `json:"processor"`
	Size       int64  `json:"size"`
	CreatedAt  int64  `json:"created_at"` // unix nanoseconds, deterministic in tests
}

// Status classifies a lookup result.
type Status string

const (
	Hit             Status = "hit"
	Miss            Status = "miss"
	SourceMismatch  Status = "source_mismatch"
	DigestMismatch  Status = "digest_mismatch"
	ProcessorChange Status = "processor_mismatch"
)

// Lookup is the result of a validated cache probe.
type Lookup struct {
	Status Status `json:"status"`
	Entry  *Entry `json:"entry,omitempty"`
	Data   []byte `json:"-"`
	Reason string `json:"reason,omitempty"`
}

// Hit reports whether the artifact may be reused.
func (l Lookup) Hit() bool { return l.Status == Hit }

// Store is a content-addressed cache rooted at a directory.
type Store struct {
	root      string
	mu        sync.Mutex
	now       func() int64
	maxBytes  int64
	curBytes  int64
	evictions int
}

// Options configures the store.
type Options struct {
	Root     string
	MaxBytes int64        // 0 means 64 MiB
	Now      func() int64 // injectable clock for deterministic entries
}

// Open creates or opens a store rooted at opts.Root.
func Open(opts Options) (*Store, error) {
	if opts.Root == "" {
		return nil, clock.New(clock.CodeInput, clock.ErrInput, "cache root required")
	}
	if opts.Now == nil {
		opts.Now = func() int64 { return 0 }
	}
	if opts.MaxBytes == 0 {
		opts.MaxBytes = 64 << 20
	}
	s := &Store{root: opts.Root, now: opts.Now, maxBytes: opts.MaxBytes}
	if err := os.MkdirAll(filepath.Join(s.root, "objects"), 0o755); err != nil {
		return nil, clock.Wrap(clock.CodeInput, err)
	}
	if err := os.MkdirAll(filepath.Join(s.root, "entries"), 0o755); err != nil {
		return nil, clock.Wrap(clock.CodeInput, err)
	}
	s.curBytes = s.treeSize()
	return s, nil
}

// Root returns the store directory.
func (s *Store) Root() string { return s.root }

// Path returns the object path for a key (not the entry metadata). Objects
// are sharded by a hash of the key so any key length is safe.
func (s *Store) Path(key string) string {
	sum := sha256.Sum256([]byte(key))
	shard := hex.EncodeToString(sum[:1])
	return filepath.Join(s.root, "objects", shard, hex.EncodeToString(sum[:])+".bin")
}

func (s *Store) entryPath(key string) string {
	return filepath.Join(s.root, "entries", key+".json")
}

// Put stores data for key, recording the source provenance. The write is
// atomic: the object is staged then renamed into place.
func (s *Store) Put(namespace, key string, e Entry, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sum := sha256.Sum256(data)
	e.Key = key
	e.Namespace = namespace
	e.Digest = hex.EncodeToString(sum[:])
	e.Size = int64(len(data))
	e.CreatedAt = s.now()
	e.Processor = strings.TrimSpace(e.Processor)

	if err := s.writeAtomic(s.Path(key), data); err != nil {
		return err
	}
	meta, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return clock.Wrap(clock.CodeInput, err)
	}
	if err := s.writeAtomic(s.entryPath(key), meta); err != nil {
		return err
	}
	s.curBytes = s.treeSize()
	s.evictIfNeeded()
	return nil
}

// Get validates a cached artifact against the caller's source and processor.
//
// A hit requires a matching source hash, processor version and object
// checksum. The recorded source path is provenance only: an identical digest
// is byte-identical content, so the same artifact may legitimately be reused
// for a second copy at a different path. A same-path replacement changes the
// hash and is therefore still a SourceMismatch, never a silent hit.
func (s *Store) Get(key string, source SourceRef) Lookup {
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, err := os.ReadFile(s.entryPath(key))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Lookup{Status: Miss, Reason: "no entry"}
		}
		return Lookup{Status: Miss, Reason: "entry unreadable: " + err.Error()}
	}
	var e Entry
	if err := json.Unmarshal(meta, &e); err != nil {
		return Lookup{Status: Miss, Reason: "entry corrupt: " + err.Error()}
	}
	if e.Processor != source.Processor {
		return Lookup{Status: ProcessorChange, Entry: &e,
			Reason: fmt.Sprintf("processor %q != %q", e.Processor, source.Processor)}
	}
	if e.SourceHash != source.Hash {
		return Lookup{Status: SourceMismatch, Entry: &e,
			Reason: fmt.Sprintf("source %s@%s != %s@%s", e.SourcePath, short(e.SourceHash), source.Path, short(source.Hash))}
	}
	data, err := os.ReadFile(s.Path(key))
	if err != nil {
		return Lookup{Status: Miss, Reason: "object missing: " + err.Error()}
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != e.Digest {
		return Lookup{Status: DigestMismatch, Entry: &e, Reason: "object checksum mismatch"}
	}
	return Lookup{Status: Hit, Entry: &e, Data: data}
}

// Invalidate drops a single entry.
func (s *Store) Invalidate(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = os.Remove(s.entryPath(key))
	_ = os.Remove(s.Path(key))
	s.curBytes = s.treeSize()
}

// InvalidateNamespace drops all entries in a namespace. Returned count is
// deterministic because entries are visited in lexical order.
func (s *Store) InvalidateNamespace(namespace string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(filepath.Join(s.root, "entries"))
	if err != nil {
		return 0
	}
	names := make([]string, 0, len(entries))
	for _, de := range entries {
		names = append(names, de.Name())
	}
	sort.Strings(names)
	n := 0
	for _, name := range names {
		p := filepath.Join(s.root, "entries", name)
		meta, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var e Entry
		if json.Unmarshal(meta, &e) != nil {
			continue
		}
		if e.Namespace == namespace {
			_ = os.Remove(p)
			_ = os.Remove(s.Path(e.Key))
			n++
		}
	}
	s.curBytes = s.treeSize()
	return n
}

// Stats summarises the store for reports.
type Stats struct {
	Entries   int   `json:"entries"`
	Bytes     int64 `json:"bytes"`
	Evictions int   `json:"evictions"`
}

// Stats returns a snapshot.
func (s *Store) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, _ := os.ReadDir(filepath.Join(s.root, "entries"))
	return Stats{Entries: len(entries), Bytes: s.curBytes, Evictions: s.evictions}
}

// Keys returns all cached keys in lexical order.
func (s *Store) Keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(filepath.Join(s.root, "entries"))
	if err != nil {
		return nil
	}
	var keys []string
	for _, de := range entries {
		name := strings.TrimSuffix(de.Name(), ".json")
		if name != de.Name() {
			keys = append(keys, name)
		}
	}
	sort.Strings(keys)
	return keys
}

// SourceRef identifies the provenance a caller expects.
type SourceRef struct {
	Path      string
	Hash      string
	Processor string
}

func short(h string) string {
	if len(h) <= 12 {
		return h
	}
	return h[:12]
}

func (s *Store) writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return clock.Wrap(clock.CodeInput, err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return clock.Wrap(clock.CodeInput, err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return clock.Wrap(clock.CodeInput, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return clock.Wrap(clock.CodeInput, err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return clock.Wrap(clock.CodeInput, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return clock.Wrap(clock.CodeInput, err)
	}
	return nil
}

func (s *Store) treeSize() int64 {
	var total int64
	_ = filepath.WalkDir(s.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// evictIfNeeded removes the oldest objects until the store fits its budget.
func (s *Store) evictIfNeeded() {
	if s.maxBytes <= 0 || s.curBytes <= s.maxBytes {
		return
	}
	entries, _ := os.ReadDir(filepath.Join(s.root, "entries"))
	type item struct {
		key string
		at  int64
	}
	var items []item
	for _, de := range entries {
		meta, err := os.ReadFile(filepath.Join(s.root, "entries", de.Name()))
		if err != nil {
			continue
		}
		var e Entry
		if json.Unmarshal(meta, &e) != nil {
			continue
		}
		items = append(items, item{key: e.Key, at: e.CreatedAt})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].at != items[j].at {
			return items[i].at < items[j].at
		}
		return items[i].key < items[j].key
	})
	for _, it := range items {
		if s.curBytes <= s.maxBytes {
			break
		}
		info, err := os.Stat(s.Path(it.key))
		_ = os.Remove(s.entryPath(it.key))
		_ = os.Remove(s.Path(it.key))
		if err == nil {
			s.curBytes -= info.Size() + 256
		}
		s.evictions++
	}
	s.curBytes = s.treeSize()
}
