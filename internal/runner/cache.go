// Package runner executes transformation plans segment by segment. The
// cache store is separate from the scan index store: a config change only
// rotates the cache key and never deletes a still-valid input index.
package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"

	"archive-lab/internal/media"
)

// Cache stores resumable per-(input,config) progress entries.
type Cache struct {
	dir string
}

// NewCache opens (creating if needed) the cache directory under stateDir.
func NewCache(stateDir string) (*Cache, error) {
	dir := filepath.Join(stateDir, "cache")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, media.Locate("cache", media.Location{Path: dir}, err, "create cache dir")
	}
	return &Cache{dir: dir}, nil
}

// Key derives the cache key from the two content digests. Either digest
// changing yields a different key, so index and config changes each
// invalidate only their own cache entries.
func Key(inputDigest, configDigest string) string {
	h := sha256.New()
	h.Write([]byte("input\x00"))
	h.Write([]byte(inputDigest))
	h.Write([]byte("\x00config\x00"))
	h.Write([]byte(configDigest))
	return hex.EncodeToString(h.Sum(nil))
}

func (c *Cache) path(key string) string {
	return filepath.Join(c.dir, key[:16]+".json")
}

// Entry is the persisted resumable state.
type Entry struct {
	Key           string          `json:"key"`
	InputDigest   string          `json:"input_digest"`
	ConfigDigest  string          `json:"config_digest"`
	Status        string          `json:"status"` // running | complete | failed
	Completed     []int           `json:"completed"`
	Segments      []SegmentResult `json:"segments"`
	FailedStage   string          `json:"failed_stage,omitempty"`
	FailedSegment int             `json:"failed_segment,omitempty"`
	Report        *Report         `json:"report,omitempty"`
}

// SegmentResult is the deterministic per-segment outcome.
type SegmentResult struct {
	Seq           int     `json:"seq"`
	BytesVerified int64   `json:"bytes_verified"`
	OutputBytes   int64   `json:"output_bytes"`
	DurationNanos int64   `json:"duration_nanos"`
	PSNRDB        float64 `json:"psnr_db"`
	PSNRAvailable bool    `json:"psnr_available"`
	Samples       int     `json:"samples"`
}

const (
	StatusRunning  = "running"
	StatusComplete = "complete"
	StatusFailed   = "failed"

	// StatusHit/StatusMiss describe cache lookup results in the report.
	StatusHit  = "hit"
	StatusMiss = "miss"
)

// Load returns a hit entry or nil for a miss. Corrupt cache files are
// treated as a miss rather than aborting the run.
func (c *Cache) Load(key string) *Entry {
	data, err := os.ReadFile(c.path(key))
	if err != nil {
		return nil
	}
	var e Entry
	if json.Unmarshal(data, &e) != nil || e.Key != key {
		return nil
	}
	return &e
}

// Save writes the entry atomically so a crash mid-write cannot corrupt the
// resume state.
func (c *Cache) Save(e *Entry) error {
	data, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return media.Locate("cache", media.Location{Path: c.path(e.Key)}, err, "encode")
	}
	tmp := c.path(e.Key) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return media.Locate("cache", media.Location{Path: tmp}, err, "write")
	}
	if err := os.Rename(tmp, c.path(e.Key)); err != nil {
		return media.Locate("cache", media.Location{Path: c.path(e.Key)}, err, "commit")
	}
	return nil
}
