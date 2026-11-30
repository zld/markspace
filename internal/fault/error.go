// Package fault defines the single error model shared by every subsystem.
//
// Every validation failure carries a stable Code and, whenever it can be
// attributed to input bytes, the first offending byte Offset. Callers must not
// string-match messages; they branch on codes. Offsets are always absolute
// positions in the named input artifact.
package fault

import (
	"errors"
	"fmt"
	"strings"
)

// Code is a stable, machine-readable error identifier. Values are part of the
// acceptance contract and must not change between releases.
type Code string

const (
	// Stream parsing.
	CodeStreamEmpty     Code = "E_STREAM_EMPTY"
	CodeStreamTruncated Code = "E_STREAM_TRUNCATED"
	CodeStreamBadHeader Code = "E_STREAM_BAD_HEADER"
	CodeStreamBadUnit   Code = "E_STREAM_BAD_UNIT"
	CodeStreamOversize  Code = "E_STREAM_OVERSIZE"
	// CodeStreamInertByte marks a corrupted byte that parses and decodes to an
	// identical result: the input changed, the output did not.
	CodeStreamInertByte  Code = "E_STREAM_INERT_BYTE"
	CodeCodecUnsupported Code = "E_CODEC_UNSUPPORTED"

	// Keyframe index.
	CodeIndexEmpty        Code = "E_INDEX_EMPTY"
	CodeIndexBadHeader    Code = "E_INDEX_BAD_HEADER"
	CodeIndexOutOfRange   Code = "E_INDEX_OUT_OF_RANGE"
	CodeIndexNotKeyframe  Code = "E_INDEX_NOT_KEYFRAME"
	CodeIndexNotMonotonic Code = "E_INDEX_NOT_MONOTONIC"
	CodeIndexDuplicate    Code = "E_INDEX_DUPLICATE"

	// Container.
	CodeContainerUnreadable Code = "E_CONTAINER_UNREADABLE"
	CodeContainerMissingBox Code = "E_CONTAINER_MISSING_BOX"
	CodeContainerBadBox     Code = "E_CONTAINER_BAD_BOX"
	CodeContainerTruncated  Code = "E_CONTAINER_TRUNCATED"
	CodeContainerOversize   Code = "E_CONTAINER_OVERSIZE"

	// Tracks.
	CodeTrackMissing         Code = "E_TRACK_MISSING"
	CodeTrackDuplicate       Code = "E_TRACK_DUPLICATE"
	CodeTrackTimeRegression  Code = "E_TRACK_TIME_REGRESSION"
	CodeTrackSliceOutOfRange Code = "E_TRACK_SLICE_OUT_OF_RANGE"
	CodeTrackBadTimescale    Code = "E_TRACK_BAD_TIMESCALE"
	CodeTrackTooMany         Code = "E_TRACK_TOO_MANY"

	// Segments and RTP.
	CodeSegmentEmpty       Code = "E_SEGMENT_EMPTY"
	CodeSegmentOutOfRange  Code = "E_SEGMENT_OUT_OF_RANGE"
	CodeSegmentRTPSequence Code = "E_SEGMENT_RTP_SEQUENCE"
	CodeSegmentRTPBoundary Code = "E_SEGMENT_RTP_BOUNDARY"
	CodeSegmentOversize    Code = "E_SEGMENT_OVERSIZE"

	// Manifest.
	CodeManifestUnreadable Code = "E_MANIFEST_UNREADABLE"
	CodeManifestVersion    Code = "E_MANIFEST_VERSION"
	CodeManifestUnknown    Code = "E_MANIFEST_UNKNOWN_REQUIRED"
	CodeManifestInvalid    Code = "E_MANIFEST_INVALID"

	// Migration and rollback.
	CodeMigrationVersion Code = "E_MIGRATION_VERSION"
	CodeMigrationStage   Code = "E_MIGRATION_STAGE"
	CodeRollbackState    Code = "E_ROLLBACK_STATE"
	CodeRollbackMixed    Code = "E_ROLLBACK_MIXED"

	// Budget and publication.
	CodeBudgetExceeded   Code = "E_BUDGET_EXCEEDED"
	CodeQualityThreshold Code = "E_QUALITY_THRESHOLD"
	CodePublishState     Code = "E_PUBLISH_STATE"

	// Offscreen measurement.
	CodeDecodeFailed Code = "E_DECODE_FAILED"
	CodePixelFailed  Code = "E_PIXEL_FAILED"
	CodeLoudness     Code = "E_LOUDNESS_INVALID"

	// Process control.
	CodeInterrupted Code = "E_INTERRUPTED"
	CodeUsage       Code = "E_USAGE"
)

// OffsetUnknown marks errors that cannot be attributed to input bytes.
const OffsetUnknown int64 = -1

// Error is the only error type crossing subsystem boundaries.
type Error struct {
	Code   Code
	Offset int64
	Detail string
	Cause  error
}

// New builds an Error with a formatted detail.
func New(code Code, offset int64, format string, args ...any) *Error {
	return &Error{Code: code, Offset: offset, Detail: fmt.Sprintf(format, args...)}
}

// Wrap attaches a code and offset to an existing error.
func Wrap(code Code, offset int64, cause error, format string, args ...any) *Error {
	return &Error{Code: code, Offset: offset, Detail: fmt.Sprintf(format, args...), Cause: cause}
}

// Error implements error. The format is fixed because it is parsed by tests:
// "CODE (offset=N): detail".
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString(string(e.Code))
	if e.Offset >= 0 {
		fmt.Fprintf(&b, " (offset=%d)", e.Offset)
	}
	if e.Detail != "" {
		b.WriteString(": ")
		b.WriteString(e.Detail)
	}
	if e.Cause != nil {
		b.WriteString(": ")
		b.WriteString(e.Cause.Error())
	}
	return b.String()
}

// Unwrap exposes the wrapped cause.
func (e *Error) Unwrap() error { return e.Cause }

// WithOffset returns a copy carrying a different offset. It never mutates the
// receiver, so codes wrapped at a lower layer stay safe to share.
func (e *Error) WithOffset(offset int64) *Error {
	c := *e
	c.Offset = offset
	return &c
}

// From extracts the first *Error in err's chain.
func From(err error) (*Error, bool) {
	var fe *Error
	if errors.As(err, &fe) {
		return fe, true
	}
	return nil, false
}

// CodeOf returns the code of err, or CodeUsage for uncoded errors.
func CodeOf(err error) Code {
	if err == nil {
		return ""
	}
	if fe, ok := From(err); ok {
		return fe.Code
	}
	return CodeUsage
}

// OffsetOf returns the input offset of err, or OffsetUnknown.
func OffsetOf(err error) int64 {
	if fe, ok := From(err); ok {
		return fe.Offset
	}
	return OffsetUnknown
}

// Process exit codes required by the acceptance contract.
const (
	ExitOK          = 0
	ExitInput       = 2
	ExitInterrupted = 3
)

// ExitCode maps an error to the required process exit status. Interruption
// outranks input failure so an operator can tell "stopped" from "rejected".
func ExitCode(err error) int {
	if err == nil {
		return ExitOK
	}
	if CodeOf(err) == CodeInterrupted {
		return ExitInterrupted
	}
	return ExitInput
}

// Interrupted builds the cancellation error. It intentionally has no offset.
func Interrupted(stage string) *Error {
	return New(CodeInterrupted, OffsetUnknown, "processing interrupted during %s", stage)
}

// IsInterrupted reports whether err is an interruption.
func IsInterrupted(err error) bool { return CodeOf(err) == CodeInterrupted }
