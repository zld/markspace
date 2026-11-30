// Package fault defines the unified error model shared by every subsystem.
//
// Every failure that refers to input data carries a stable machine-readable
// Code, the byte Offset inside the offending input (when applicable), the
// TrackID it belongs to (zero when not track-scoped) and the DAG Node whose
// dependency chain produced it (empty when not running inside the scheduler).
package fault

import (
	"errors"
	"fmt"
)

// Stable error codes. They are part of the public contract: tests and the
// acceptance script match on them, so do not renumber existing entries.
const (
	CodeUnknown            = "E_UNKNOWN"
	CodeTruncatedPacket    = "E_TRUNCATED_PACKET"
	CodeInvalidRTP         = "E_INVALID_RTP"
	CodeBadEnvelope        = "E_BAD_ENVELOPE"
	CodeMissingSegment     = "E_MISSING_SEGMENT"
	CodeCorruptBox         = "E_CORRUPT_BOX"
	CodeTruncatedContainer = "E_TRUNCATED_CONTAINER"
	CodeEmptyInput         = "E_EMPTY_INPUT"
	CodeEmptyRange         = "E_EMPTY_RANGE"
	CodeDuplicateTrack     = "E_DUPLICATE_TRACK"
	CodeUnrepresentable    = "E_UNREPRESENTABLE_TIME"
	CodeNoSuchTrack        = "E_NO_SUCH_TRACK"
	CodeJournalCorrupt     = "E_JOURNAL_CORRUPT"
	CodeChecksumMismatch   = "E_CHECKSUM_MISMATCH"
	CodeNodeFailed         = "E_NODE_FAILED"
	CodeBlockedDependency  = "E_BLOCKED_DEPENDENCY"
	CodeLimitExceeded      = "E_LIMIT_EXCEEDED"
	CodeBadArgument        = "E_BAD_ARGUMENT"
)

// Error is the structured error type used across the media kernel.
type Error struct {
	Code    string // stable code from the list above
	Message string // human-readable explanation
	Offset  int64  // byte offset in the offending input; -1 when unknown
	TrackID uint32 // affected track; 0 when not track-scoped
	Node    string // DAG node name; "" outside the scheduler
	Cause   error  // wrapped error, may be nil
}

// New builds an Error. Offset is initialized to -1 (unknown).
func New(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Offset: -1}
}

// AtOffset returns a copy with the byte offset set.
func (e *Error) AtOffset(off int64) *Error { c := *e; c.Offset = off; return &c }

// AtTrack returns a copy with the track id set.
func (e *Error) AtTrack(track uint32) *Error { c := *e; c.TrackID = track; return &c }

// AtNode returns a copy with the node name set.
func (e *Error) AtNode(node string) *Error { c := *e; c.Node = node; return &c }

// Wrap returns a copy carrying the given cause.
func (e *Error) Wrap(cause error) *Error { c := *e; c.Cause = cause; return &c }

func (e *Error) Error() string {
	s := e.Code + ": " + e.Message
	if e.Offset >= 0 {
		s += fmt.Sprintf(" (offset=%d)", e.Offset)
	}
	if e.TrackID != 0 {
		s += fmt.Sprintf(" (track=%d)", e.TrackID)
	}
	if e.Node != "" {
		s += fmt.Sprintf(" (node=%s)", e.Node)
	}
	if e.Cause != nil {
		s += ": " + e.Cause.Error()
	}
	return s
}

func (e *Error) Unwrap() error { return e.Cause }

// AsError extracts a *Error from err, wrapping unknown errors in CodeUnknown.
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	var fe *Error
	if errors.As(err, &fe) {
		return fe
	}
	return &Error{Code: CodeUnknown, Message: err.Error(), Offset: -1, Cause: err}
}

// Root follows the wrapped-cause chain to its deepest *Error. Retry and
// scheduler layers annotate failures with their node name but must not hide
// the originating stable code and byte offset from callers.
func Root(err error) *Error {
	if err == nil {
		return nil
	}
	var fe *Error
	if !errors.As(err, &fe) {
		// Plain OS/stdlib error: represent it once without re-wrapping itself.
		return &Error{Code: CodeUnknown, Message: err.Error(), Offset: -1, Cause: err}
	}
	for {
		var next *Error
		if !errors.As(fe.Cause, &next) || next == fe {
			return fe
		}
		fe = next
	}
}

// AtOffset annotates any error with a byte offset. Unknown errors are first
// converted to the structured form so the offset is never lost.
func AtOffset(err error, off int64) error {
	if err == nil {
		return nil
	}
	return AsError(err).AtOffset(off)
}

// AtTrack annotates any error with a track id.
func AtTrack(err error, track uint32) error {
	if err == nil {
		return nil
	}
	return AsError(err).AtTrack(track)
}

// AtNode annotates any error with a DAG node name.
func AtNode(err error, node string) error {
	if err == nil {
		return nil
	}
	return AsError(err).AtNode(node)
}
