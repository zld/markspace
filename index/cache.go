package index

// Cache is an in-memory metadata cache keyed by (path, metadata digest). A
// metadata-only change produces a new key, so stale events can never be served
// under the new fingerprint; they simply become unreachable and are evicted.
type Cache struct {
	entries   map[string]cacheEntry
	maxBytes  int
	curBytes  int
	order     []string // insertion order, for FIFO eviction
	Hits      int64
	Misses    int64
	Evictions int64
}

type cacheEntry struct {
	events []byte // opaque encoded payload
	size   int
}

// NewCache builds a cache holding at most maxBytes of payload. A non-positive
// limit means unbounded.
func NewCache(maxBytes int) *Cache {
	return &Cache{entries: map[string]cacheEntry{}, maxBytes: maxBytes}
}

func cacheKey(path string, fp Fingerprint) string {
	return path + "\x00" + fp.Content.Hex() + "\x00" + fp.Metadata.Hex()
}

// Get returns cached metadata bytes for the exact fingerprint.
func (c *Cache) Get(path string, fp Fingerprint) ([]byte, bool) {
	e, ok := c.entries[cacheKey(path, fp)]
	if !ok {
		c.Misses++
		return nil, false
	}
	c.Hits++
	return e.events, true
}

// Put stores metadata bytes. A nil payload is cached too, so a file with no
// timed metadata is not re-scanned.
func (c *Cache) Put(path string, fp Fingerprint, payload []byte) {
	k := cacheKey(path, fp)
	if old, ok := c.entries[k]; ok {
		c.curBytes -= old.size
		delete(c.entries, k)
	}
	size := len(payload)
	c.entries[k] = cacheEntry{events: payload, size: size}
	c.curBytes += size
	c.order = append(c.order, k)
	c.evict()
}

func (c *Cache) evict() {
	if c.maxBytes <= 0 {
		return
	}
	for c.curBytes > c.maxBytes && len(c.order) > 0 {
		k := c.order[0]
		c.order = c.order[1:]
		if e, ok := c.entries[k]; ok {
			c.curBytes -= e.size
			delete(c.entries, k)
			c.Evictions++
		}
	}
}

// Invalidate drops every entry for a path, regardless of fingerprint. Used
// when an input disappears.
func (c *Cache) Invalidate(path string) {
	for k, e := range c.entries {
		if len(k) > len(path) && k[:len(path)] == path && k[len(path)] == 0 {
			c.curBytes -= e.size
			delete(c.entries, k)
		}
	}
	kept := c.order[:0]
	for _, k := range c.order {
		if _, ok := c.entries[k]; ok {
			kept = append(kept, k)
		}
	}
	c.order = kept
}

// Len returns the number of live entries.
func (c *Cache) Len() int { return len(c.entries) }
