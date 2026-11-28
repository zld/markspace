// Package asset models media versions and the fingerprints used to decide
// which caches and indexes a change invalidates.
package asset

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"sort"

	"archivectl/internal/clock"
)

// ProcessorVersion is the semantic version of the parsing pipeline. Every
// cache entry records it so that algorithm changes invalidate old results.
const ProcessorVersion = "archivectl/1.0.0"

// Fingerprint identifies one physical media version. The four digests are
// deliberately independent so that re-wrapping (container change) does not
// invalidate essence caches, and metadata-only edits do not force a reindex.
type Fingerprint struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	Raw       string `json:"raw_sha256"`       // whole-file digest
	Content   string `json:"content_sha256"`   // media essence digest
	Container string `json:"container_sha256"` // box/layout structure digest
	Metadata  string `json:"metadata_sha256"`  // metadata-only digest
	Processor string `json:"processor_version"`
}

// ChangeSet reports which derived artifacts a version change invalidates.
type ChangeSet struct {
	New       bool
	Raw       bool
	Content   bool
	Container bool
	Metadata  bool
	Processor bool
}

// Any reports whether at least one dimension changed.
func (c ChangeSet) Any() bool {
	return c.New || c.Raw || c.Content || c.Container || c.Metadata || c.Processor
}

// Invalidations lists the cache namespaces to drop, most specific first.
func (c ChangeSet) Invalidations() []string {
	var out []string
	if c.New || c.Processor || c.Content {
		out = append(out, "content")
	}
	if c.New || c.Processor || c.Content || c.Container {
		out = append(out, "container-index")
	}
	if c.New || c.Processor || c.Content || c.Metadata {
		out = append(out, "metadata-index")
	}
	return out
}

// Classify compares f with a previous fingerprint. An empty previous value
// marks a new version.
func (f Fingerprint) Classify(prev Fingerprint) ChangeSet {
	if prev.Raw == "" && prev.Content == "" && prev.Container == "" && prev.Metadata == "" {
		return ChangeSet{New: true, Raw: true, Content: true, Container: true, Metadata: true, Processor: true}
	}
	return ChangeSet{
		Raw:       f.Raw != prev.Raw,
		Content:   f.Content != prev.Content,
		Container: f.Container != prev.Container,
		Metadata:  f.Metadata != prev.Metadata,
		Processor: f.Processor != prev.Processor,
	}
}

// DigestBytes returns the hex SHA-256 of b.
func DigestBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// DigestFile streams a file through SHA-256 without loading it into memory.
func DigestFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, clock.Wrap(clock.CodeInput, err)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, clock.Wrap(clock.CodeInput, err)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// NewDigest returns a SHA-256 hash for canonical fingerprint construction.
func NewDigest() hash.Hash { return sha256.New() }

// WriteString feeds a length-prefixed UTF-8 string into h. Length prefixes
// prevent ambiguous concatenations.
func WriteString(h hash.Hash, s string) {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(len(s)))
	h.Write(buf[:])
	h.Write([]byte(s))
}

// WriteInt feeds a length-prefixed decimal integer into h.
func WriteInt(h hash.Hash, v int64) {
	WriteString(h, fmt.Sprintf("%d", v))
}

// WriteBool feeds a canonical boolean into h.
func WriteBool(h hash.Hash, v bool) {
	if v {
		WriteString(h, "1")
		return
	}
	WriteString(h, "0")
}

// WriteBytes feeds a length-prefixed byte slice into h.
func WriteBytes(h hash.Hash, b []byte) {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], uint64(len(b)))
	h.Write(buf[:])
	h.Write(b)
}

// Canonical joins strings with length prefixes and returns their hex digest.
func Canonical(parts ...string) string {
	h := NewDigest()
	for _, p := range parts {
		WriteString(h, p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ContentKey returns the cache key for an essence payload. The processor
// version is part of the key so upgrades never read stale artifacts.
func ContentKey(contentDigest string) string {
	return Canonical("content", ProcessorVersion, contentDigest)
}

// ContainerKey returns the cache key for a container index.
func ContainerKey(containerDigest string) string {
	return Canonical("container-index", ProcessorVersion, containerDigest)
}

// MetadataKey returns the cache key for a metadata index.
func MetadataKey(metadataDigest string) string {
	return Canonical("metadata-index", ProcessorVersion, metadataDigest)
}

// SubtitleKey returns the cache key for a parsed subtitle timeline. Parsing
// depends only on the raw bytes, so the raw digest is the source of truth.
func SubtitleKey(rawDigest string) string {
	return Canonical("subtitle-parse", ProcessorVersion, rawDigest)
}

// SortedPaths returns a deterministic copy of paths ordered lexically.
func SortedPaths(paths []string) []string {
	out := append([]string(nil), paths...)
	sort.Strings(out)
	return out
}

// AlignmentNs is the absolute difference between two nanosecond timestamps.
func AlignmentNs(a, b int64) int64 {
	if a > b {
		return a - b
	}
	return b - a
}
