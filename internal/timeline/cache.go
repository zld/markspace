package timeline

import "mediacore/internal/ebml"

// CacheEntry is one reusable transform result keyed by source path.
type CacheEntry struct {
	// Finger is the fingerprint triple captured when the entry was produced.
	Finger Fingerprint
	// Track identifies the audio track the entry was rendered for.
	Track uint64
	// InputFrames and OutputFrames support frame accounting on reuse.
	InputFrames  int64
	OutputFrames int64
	// Payload is the deterministic rendered output (PCM s16le stereo).
	Payload []byte
}

// CacheInvalidation explains a rejected cache entry.
type CacheInvalidation struct {
	Path   string
	Reason string
	Before Fingerprint
	After  Fingerprint
}

// Cache is the in-process store for transform results. It is deliberately
// local and in-memory: the kernel runs offline and must never serve stale
// bytes after a same-path replacement.
type Cache struct {
	entries map[string]*CacheEntry
}

// NewCache creates an empty cache.
func NewCache() *Cache { return &Cache{entries: map[string]*CacheEntry{}} }

// Len returns the number of live entries.
func (c *Cache) Len() int { return len(c.entries) }

// Put stores (or replaces) the entry for path.
func (c *Cache) Put(path string, e *CacheEntry) {
	cp := *e
	cp.Payload = append([]byte(nil), e.Payload...)
	c.entries[path] = &cp
}

// Get returns a copy of the entry for path, if present.
func (c *Cache) Get(path string) (*CacheEntry, bool) {
	e, ok := c.entries[path]
	if !ok {
		return nil, false
	}
	cp := *e
	cp.Payload = append([]byte(nil), e.Payload...)
	return &cp, true
}

// Invalidate removes the entry for path unconditionally.
func (c *Cache) Invalidate(path string) { delete(c.entries, path) }

// Check applies the three-scope invalidation matrix and returns the reason
// the cache cannot be reused (nil means a hit). The cache stores rendered
// output keyed by material parameters, so it responds to wholesale
// replacement and metadata changes but not to container-only reframing.
func (c *Cache) Check(path string, now Fingerprint) *CacheInvalidation {
	e, ok := c.entries[path]
	if !ok {
		return &CacheInvalidation{Path: path, Reason: ReasonCacheAbsent, After: now}
	}
	old := e.Finger
	switch {
	case old.Metadata != now.Metadata:
		// Rendered parameters are stale; framing changes are irrelevant to a
		// cache row keyed by material parameters.
		return &CacheInvalidation{Path: path, Reason: ReasonMetadataChanged, Before: old, After: now}
	case old.Container != now.Container:
		// Reframing only: the index rebuilds but the cached rendering survives.
		return nil
	case old.File != now.File:
		// Bytes changed with identical logical scopes: a same-path replacement.
		return &CacheInvalidation{Path: path, Reason: ReasonFileReplaced, Before: old, After: now}
	}
	return nil
}

// CacheDecision is the combined verdict for an index/cache lookup.
type CacheDecision struct {
	IndexReason string // empty when the index is reusable
	CacheReason string // empty when the cache is reusable
}

// Evaluate runs the full lifecycle matrix for one (path, fingerprint) pair.
func Evaluate(c *Cache, idx *Index, path string, now Fingerprint) CacheDecision {
	d := CacheDecision{}
	if iv := CheckIndex(idx, now); iv != nil {
		d.IndexReason = iv.Reason
	}
	if iv := c.Check(path, now); iv != nil {
		d.CacheReason = iv.Reason
	}
	return d
}

// RecoveredCodes is the set of parse errors treated as isolated block faults.
func RecoveredCodes() map[string]bool {
	return map[string]bool{
		ebml.CodeBadBlock: true, ebml.CodeDuplicateBlock: true,
		ebml.CodeMissingTimecode: true,
	}
}
