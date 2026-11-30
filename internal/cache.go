package internal

import (
	"sync"
)

// Encapsulation captures the packaging parameters that change how a segment
// must be interpreted independently of its payload bytes.
type Encapsulation struct {
	Timescale uint32 `json:"timescale"`
	TfdtBytes int    `json:"tfdt_bytes"`
	TrackID   uint32 `json:"track_id"`
	Container string `json:"container"` // e.g. "cmaf" / "fmp4"
}

// CacheKey is the four-dimensional identity required by the spec: path,
// content fingerprint, encapsulation and metadata version. Two entries with
// the same path but differing in any other dimension never alias.
type CacheKey struct {
	Path            string        `json:"path"`
	ContentFP       string        `json:"content_fp"`
	Encapsulation   Encapsulation `json:"encapsulation"`
	MetadataVersion string        `json:"metadata_version"`
}

// Fingerprint collapses the key into one stable hash for map identity.
func (k CacheKey) Fingerprint() string {
	return MustMetadataFingerprint(k)
}

// CacheEntry stores a parse result plus the key that produced it.
type CacheEntry struct {
	Key    CacheKey    `json:"key"`
	Parsed *ParsedFile `json:"parsed"`
	Hits   int         `json:"hits"`
}

// ParseCache memoizes ParseFile results. It is safe for concurrent use.
//
// Invalidation semantics (explicit, never silent):
//   - same path, replaced bytes (different ContentFP): InvalidatePath evicts
//     every entry for the path and the segment index must drop it too;
//   - encapsulation change (same content): InvalidateEncapsulation evicts only
//     entries whose packaging parameters differ;
//   - metadata-only update (same content and encapsulation, new version):
//     InvalidateMetadata evicts the old version, keeping content-derived data.
type ParseCache struct {
	mu      sync.RWMutex
	entries map[string]*CacheEntry // keyed by CacheKey.Fingerprint()
}

// NewParseCache returns an empty cache.
func NewParseCache() *ParseCache {
	return &ParseCache{entries: map[string]*CacheEntry{}}
}

// Get returns a cached entry whose full key matches, or nil.
func (c *ParseCache) Get(key CacheKey) *CacheEntry {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if e, ok := c.entries[key.Fingerprint()]; ok {
		return e
	}
	return nil
}

// Put stores an entry, overwriting any previous entry with the same key.
func (c *ParseCache) Put(key CacheKey, parsed *ParsedFile) *CacheEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := &CacheEntry{Key: key, Parsed: parsed}
	c.entries[key.Fingerprint()] = e
	return e
}

// GetOrParse returns the cached parse result or parses once and stores it.
func (c *ParseCache) GetOrParse(key CacheKey, data []byte) (*ParsedFile, error) {
	if e := c.Get(key); e != nil {
		c.mu.Lock()
		e.Hits++
		c.mu.Unlock()
		return e.Parsed, nil
	}
	parsed, err := ParseFile(key.Path, data)
	if err != nil {
		return nil, err
	}
	c.Put(key, parsed)
	return parsed, nil
}

// InvalidatePath evicts every entry for a path (content replacement case).
// It returns the number of evicted entries.
func (c *ParseCache) InvalidatePath(path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for fp, e := range c.entries {
		if e.Key.Path == path {
			delete(c.entries, fp)
			n++
		}
	}
	return n
}

// InvalidateEncapsulation evicts entries for a path whose encapsulation no
// longer matches. Content-identical repackages reuse nothing stale.
func (c *ParseCache) InvalidateEncapsulation(path string, enc Encapsulation) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for fp, e := range c.entries {
		if e.Key.Path == path && e.Key.Encapsulation != enc {
			delete(c.entries, fp)
			n++
		}
	}
	return n
}

// InvalidateMetadata evicts entries for a path whose metadata version differs.
func (c *ParseCache) InvalidateMetadata(path, version string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for fp, e := range c.entries {
		if e.Key.Path == path && e.Key.MetadataVersion != version {
			delete(c.entries, fp)
			n++
		}
	}
	return n
}

// Len reports the current number of cached entries.
func (c *ParseCache) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.entries)
}
