// Package fault defines the unified error model shared by every relayctl
// subsystem. Errors carry a stable machine-readable code, the originating
// component and a source location (track index, packet number or byte offset)
// so a receiving node can pinpoint the first unparseable input.
package fault

import (
	"errors"
	"fmt"
)

// Code is the stable identifier of an error condition. Nodes must be able to
// rely on these strings across versions, so they are plain constants rather
// than free-form messages.
type Code string

const (
	CodeNone             Code = ""
	CodeNegativeDuration Code = "NEGATIVE_DURATION"
	CodeClipOutOfRange   Code = "CLIP_OUT_OF_RANGE"
	CodeUnconvertibleTS  Code = "UNCONVERTIBLE_TIMESTAMP"
	CodeInvalidTimebase  Code = "INVALID_TIMEBASE"
	CodeMalformedRTP     Code = "MALFORMED_RTP"
	CodeTruncatedBox     Code = "TRUNCATED_BOX"
	CodeBadLength        Code = "BAD_LENGTH_FIELD"
	CodeDepthExceeded    Code = "SCAN_DEPTH_EXCEEDED"
	CodeSizeExceeded     Code = "SIZE_LIMIT_EXCEEDED"
	CodeMissingIndex     Code = "MISSING_INDEX"
	CodeDigestMismatch   Code = "DIGEST_MISMATCH"
	CodeCheckpointStale  Code = "CHECKPOINT_STALE"
	CodeConstraint       Code = "NO_FEASIBLE_PLAN"
	CodeBlocked          Code = "BLOCKED_BY_DEPENDENCY"
	CodeTaskFailed       Code = "TASK_FAILED"
	CodeUndeliverable    Code = "UNDENDELIVERABLE"
	CodeChecksum         Code = "CHECKSUM_FAILURE"
	CodeIO               Code = "IO_FAILURE"
)

// Location identifies where an error was observed. All fields are optional;
// a byte offset is used for box scans, track/packet indices for timelines.
type Location struct {
	Component string `json:"component,omitempty"`
	Track     int    `json:"track,omitempty"`
	Packet    int    `json:"packet,omitempty"`
	Box       string `json:"box,omitempty"`
	// Offset is the absolute byte offset of the first unparseable byte.
	Offset int64 `json:"offset,omitempty"`
}

// Error is the unified fault type. Use Code to branch programmatically and
// Location to report the offending input position.
type Error struct {
	Code Code
	Msg  string
	Loc  Location
}

func (e *Error) Error() string {
	prefix := string(e.Code)
	if e.Loc.Component != "" {
		prefix += " @" + e.Loc.Component
	}
	if e.Loc.Track != 0 || e.Loc.Packet != 0 {
		prefix += fmt.Sprintf(" [track=%d packet=%d]", e.Loc.Track, e.Loc.Packet)
	}
	if e.Loc.Box != "" {
		prefix += " [box=" + e.Loc.Box + "]"
	}
	if e.Loc.Offset >= 0 {
		prefix += fmt.Sprintf(" [offset=%d]", e.Loc.Offset)
	}
	if e.Msg != "" {
		return prefix + ": " + e.Msg
	}
	return prefix
}

// New builds a fault with the given code and message.
func New(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...), Loc: Location{Offset: -1}}
}

// At returns a copy of the fault with the location filled in.
func (e *Error) At(loc Location) *Error {
	cp := *e
	if loc.Component != "" {
		cp.Loc.Component = loc.Component
	}
	if loc.Track != 0 {
		cp.Loc.Track = loc.Track
	}
	if loc.Packet != 0 {
		cp.Loc.Packet = loc.Packet
	}
	if loc.Box != "" {
		cp.Loc.Box = loc.Box
	}
	if loc.Offset >= 0 {
		cp.Loc.Offset = loc.Offset
	}
	return &cp
}

// AtOffset is a shortcut for annotating a fault with an absolute byte offset.
func AtOffset(err error, component string, offset int64) *Error {
	return As(err).At(Location{Component: component, Offset: offset})
}

// As extracts a *Error from any error value, wrapping unknown errors as
// CodeIO so callers always get the unified model.
func As(err error) *Error {
	if err == nil {
		return nil
	}
	var fe *Error
	if errors.As(err, &fe) {
		return fe
	}
	return &Error{Code: CodeIO, Msg: err.Error(), Loc: Location{Offset: -1}}
}

// Is reports whether err carries the given code.
func Is(err error, code Code) bool {
	if err == nil {
		return code == CodeNone
	}
	var fe *Error
	if errors.As(err, &fe) {
		return fe.Code == code
	}
	return false
}

// ExitCode maps a fault code to the relayctl process exit convention:
// 2 signals corrupt input, 3 an infeasible plan, 4 a verification failure,
// 1 any other runtime fault.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	switch As(err).Code {
	case CodeTruncatedBox, CodeBadLength, CodeMalformedRTP,
		CodeNegativeDuration, CodeClipOutOfRange, CodeUnconvertibleTS,
		CodeInvalidTimebase, CodeDepthExceeded, CodeSizeExceeded,
		CodeMissingIndex, CodeDigestMismatch:
		return 2
	case CodeConstraint, CodeBlocked:
		return 3
	case CodeChecksum, CodeUndeliverable, CodeCheckpointStale:
		return 4
	default:
		return 1
	}
}
