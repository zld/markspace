// Package cache is a content-addressed, disk-backed render cache.
//
// Entries are keyed by the source fingerprint (content plus container
// hash) and a hash of the processing parameters, so changing either the
// input bytes or the target settings naturally produces a cache miss.
// Because the key never contains the file path, replacing a file at the
// same path cannot accidentally reuse the old render: the replacement
// gets a new fingerprint and therefore a new key. InvalidatePath also
// proactively drops every entry recorded against a replaced path.
//
// Every Get re-verifies the cached output digest; a tampered or partial
// blob is treated as a miss and removed. Index updates are atomic and
// serialized by an in-process mutex.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"continuity/internal/fault"
	"continuity/internal/fingerprint"
	"continuity/internal/safe"
)

const (
	blobDir = "blobs"
	indexFile = "index.json"
	tempSuffix = ".tmp"
)

// Entry is the recorded description of one cached render.
type Entry struct {
	Key          string                  `json:"key"`
	SourcePath   string                  `json:"source_path"`
	Fingerprint  fingerprint.Fingerprint `json:"fingerprint"`
	ParamsHash   string                  `json:"params_hash"`
	OutputName   string                  `json:"output_name"`
	OutputSHA256 string                  `json:"output_sha256"`
	OutputSize   int64                   `json:"output_size"`
}

// Cache owns one cache directory.
type Cache struct {
	root    string
	mu      sync.Mutex
	entries map[string]Entry
}

// Open loads (or initializes) a cache rooted at root.
func Open(root string) (*Cache, error) {
	if filepath.IsAbs(root) == false {
		abs, err := filepath.Abs(root)
		if err != nil {
			return nil, fault.WithPath(err, root)
		}
		root = abs
	}
	if err := os.MkdirAll(filepath.Join(root, blobDir), 0o755); err != nil {
		return nil, fault.WithPath(err, root)
	}
	c := &Cache{root: root, entries: map[string]Entry{}}
	if err := c.load(); err != nil {
		return nil, err
	}
	return c, nil
}

// Key combines fingerprint and parameters into the cache key.
func Key(fp fingerprint.Fingerprint, paramsHash string) string {
	return fp.ContentKey() + ":" + paramsHash
}

func (c *Cache) indexPath() string { return filepath.Join(c.root, indexFile) }

func (c *Cache) load() error {
	raw, err := os.ReadFile(c.indexPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fault.WithPath(err, c.indexPath())
	}
	var stored map[string]Entry
	if err := json.Unmarshal(raw, &stored); err != nil {
		return fault.New(fault.CodeState, "cache index unreadable: %v", err)
	}
	c.entries = stored
	return nil
}

// persist writes the index through a temp file and rename so a crash
// never leaves a half-written index behind.
func (c *Cache) persist() error {
	keys := make([]string, 0, len(c.entries))
	for k := range c.entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ordered := make(map[string]Entry, len(keys))
	for _, k := range keys {
		ordered[k] = c.entries[k]
	}
	raw, err := json.MarshalIndent(ordered, "", "  ")
	if err != nil {
		return fault.New(fault.CodeState, "cache index encode: %v", err)
	}
	tmp := c.indexPath() + tempSuffix
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return fault.WithPath(err, tmp)
	}
	if err := os.Rename(tmp, c.indexPath()); err != nil {
		return fault.WithPath(err, c.indexPath())
	}
	return nil
}

// Get returns a verified entry. A missing or corrupted blob yields
// (nil, false) and the stale record is evicted.
func (c *Cache) Get(key string) (*Entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	blob := c.blobPath(e.OutputName)
	sum, size, err := hashFile(blob)
	if err != nil || sum != e.OutputSHA256 || size != e.OutputSize {
		delete(c.entries, key)
		_ = os.Remove(blob)
		_ = c.persist()
		return nil, false
	}
	copy := e
	return &copy, true
}

// Put stores src as the cached output for entry. The blob is copied into
// the cache and its digest is recorded; callers must fill every Entry
// field except OutputSHA256/OutputSize, which are computed here.
func (c *Cache) Put(entry Entry, src string) (*Entry, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	safeName, err := safe.Join(filepath.Join(c.root, blobDir), entry.Key+".bin")
	if err != nil {
		return nil, err
	}
	sum, size, err := hashFile(src)
	if err != nil {
		return nil, fault.WithPath(err, src)
	}
	tmp := safeName + tempSuffix
	if err := copyFile(src, tmp); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, safeName); err != nil {
		return nil, fault.WithPath(err, safeName)
	}
	entry.OutputName = filepath.Base(safeName)
	entry.OutputSHA256 = sum
	entry.OutputSize = size
	c.entries[entry.Key] = entry
	if err := c.persist(); err != nil {
		return nil, err
	}
	copy := entry
	return &copy, nil
}

// BlobPath returns the absolute path of a cached output.
func (c *Cache) BlobPath(e Entry) string { return c.blobPath(e.OutputName) }

func (c *Cache) blobPath(name string) string {
	p, err := safe.Join(filepath.Join(c.root, blobDir), name)
	if err != nil {
		return filepath.Join(c.root, blobDir, filepath.Base(name))
	}
	return p
}

// InvalidatePath drops every entry recorded against sourcePath. It
// returns the number of entries removed.
func (c *Cache) InvalidatePath(sourcePath string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	removed := 0
	for k, e := range c.entries {
		if e.SourcePath == sourcePath {
			_ = os.Remove(c.blobPath(e.OutputName))
			delete(c.entries, k)
			removed++
		}
	}
	if removed > 0 {
		_ = c.persist()
	}
	return removed
}

// InvalidateKey drops a single entry.
func (c *Cache) InvalidateKey(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[key]; ok {
		_ = os.Remove(c.blobPath(e.OutputName))
		delete(c.entries, key)
		_ = c.persist()
	}
}

// Len reports the number of live entries.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func hashFile(path string) (string, int64, error) {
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

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fault.WithPath(err, src)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return fault.WithPath(err, dst)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(dst)
		return fault.WithPath(err, dst)
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return fault.WithPath(err, dst)
	}
	return out.Close()
}
