package timeline

import (
	"crypto/sha256"
	"encoding/hex"
)

// Fingerprint is a deterministic, hex-encoded content digest. Three scopes
// are maintained independently because they invalidate different artifacts.
type Fingerprint struct {
	// File summarizes every input byte (the "file summary"). Any replacement
	// at the same path changes it.
	File string
	// Container covers framing bytes: element IDs, sizes, offsets and block
	// envelopes, but not codec payload or descriptive metadata.
	Container string
	// Metadata covers track parameters and descriptive header fields.
	Metadata string
}

// SumFile returns the file-summary fingerprint of raw bytes.
func SumFile(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// SumBytes is the shared digest helper used for scoped fingerprints.
func SumBytes(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// TrackAnchor is one index entry: where a track's data starts and how it is
// parameterized.
type TrackAnchor struct {
	Track    uint64
	Offset   int64
	Rate     float64
	Channels uint64
	CodecID  string
}

// Index is the reusable per-material track/event index.
type Index struct {
	// Fingerprints captured when the index was built.
	Finger Fingerprint
	// Tracks is the ordered track anchor list.
	Tracks []TrackAnchor
	// Events is the normalized nanosecond event order.
	Events []Event
	// Path is the source path the index was built from.
	Path string
}

// IndexInvalidation explains why an index was rejected.
type IndexInvalidation struct {
	Reason string
	Before Fingerprint
	After  Fingerprint
}

// CheckIndex decides whether a cached index is still valid against freshly
// computed fingerprints. The index maps offsets and block envelopes, so any
// framing (container) change invalidates it; a same-path replacement does as
// well. Metadata-only edits leave the framing index reusable.
func CheckIndex(idx *Index, now Fingerprint) *IndexInvalidation {
	if idx == nil {
		return &IndexInvalidation{Reason: ReasonIndexAbsent, After: now}
	}
	old := idx.Finger
	switch {
	case old.Container != now.Container:
		// Framing moved. The container fingerprint alone distinguishes a
		// reframing from a metadata edit; a simultaneous metadata change is
		// still reported through the framing reason for the index, since the
		// index's offsets are stale either way.
		return &IndexInvalidation{Reason: ReasonContainerChanged, Before: old, After: now}
	case old.Metadata != now.Metadata:
		// Descriptive scope changed but framing is intact: index survives.
		return nil
	case old.File != now.File:
		// Bytes changed with identical logical scopes: a same-path replacement
		// whose new framing happens to match the old one.
		return &IndexInvalidation{Reason: ReasonFileReplaced, Before: old, After: now}
	}
	return nil
}

// Stable invalidation reason codes used by both index and cache reports.
const (
	ReasonIndexAbsent      = "index-absent"
	ReasonFileReplaced     = "file-replaced"
	ReasonContainerChanged = "container-changed"
	ReasonMetadataChanged  = "metadata-changed"
	ReasonCacheAbsent      = "cache-absent"
)

// BuildIndex constructs an index from normalized events and track anchors.
func BuildIndex(path string, finger Fingerprint, tracks []TrackAnchor, events []Event) *Index {
	return &Index{
		Finger: finger, Path: path,
		Tracks: append([]TrackAnchor(nil), tracks...),
		Events: append([]Event(nil), events...),
	}
}
