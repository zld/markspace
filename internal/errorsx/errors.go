// Package errorsx defines the structured error model shared by every
// subsystem. Every parse/validation failure carries the input path, the
// segment sequence number (when applicable) and a stable machine-readable
// category so that failures propagate deterministically from the manifest
// parser through the indexer into task state.
package errorsx

import (
	"errors"
	"fmt"
)

// Category is a stable, machine-readable error category.
type Category string

const (
	// CatInvalidDuration: a declared segment/sample duration is negative,
	// zero where it must be positive, or exceeds the configured limit.
	CatInvalidDuration Category = "invalid_duration"
	// CatMissingSegment: the manifest references a segment that is absent
	// or the sequence has a gap.
	CatMissingSegment Category = "missing_segment"
	// CatTimeRegress: segment or RTP timestamps move backwards.
	CatTimeRegress Category = "time_regression"
	// CatTruncatedBox: an fMP4 box header/payload is shorter than declared.
	CatTruncatedBox Category = "truncated_box"
	// CatBoxBoundary: a box size exceeds its container or the file limit.
	CatBoxBoundary Category = "box_boundary"
	// CatRTPSequence: RTP sequence numbers are duplicated or go backwards.
	CatRTPSequence Category = "rtp_sequence"
	// CatPathEscape: a referenced path escapes the allowed root directory.
	CatPathEscape Category = "path_escape"
	// CatLimitExceeded: a file or segment exceeds a configured limit.
	CatLimitExceeded Category = "limit_exceeded"
	// CatMalformed: a structurally invalid manifest or media unit.
	CatMalformed Category = "malformed"
	// CatStorage: a persistence (SQLite/atomic write) failure.
	CatStorage Category = "storage"
	// CatTask: a task state-machine failure.
	CatTask Category = "task"
)

// Error is the structured error carried across subsystem boundaries.
type Error struct {
	// Category is the machine-readable failure class.
	Category Category
	// Path is the offending input path (manifest or segment file).
	Path string
	// Segment is the segment sequence number; -1 when not applicable.
	Segment int
	// Detail is a human-readable explanation.
	Detail string
}

// New builds a structured error. Segment is -1 when not applicable.
func New(cat Category, path string, segment int, detail string) *Error {
	return &Error{Category: cat, Path: path, Segment: segment, Detail: detail}
}

// Error implements the error interface.
func (e *Error) Error() string {
	if e.Segment >= 0 {
		return fmt.Sprintf("%s: path=%s segment=%d: %s", e.Category, e.Path, e.Segment, e.Detail)
	}
	return fmt.Sprintf("%s: path=%s: %s", e.Category, e.Path, e.Detail)
}

// AsError extracts a *errorsx.Error from err, if present.
func AsError(err error) (*Error, bool) {
	var se *Error
	if errors.As(err, &se) {
		return se, true
	}
	return nil, false
}

// Is reports whether err carries the given category.
func Is(err error, cat Category) bool {
	se, ok := AsError(err)
	return ok && se.Category == cat
}

// Wrap annotates a non-structured error with the structured model while
// keeping it unwrappable via errors.Is/As.
func Wrap(cat Category, path string, segment int, err error) *Error {
	return &Error{Category: cat, Path: path, Segment: segment, Detail: err.Error()}
}
