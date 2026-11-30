// Package fault defines the common located-error type used by every
// subsystem of the continuity kernel. All user-facing failures carry a
// machine-readable code, the offending file path, the track number (when
// applicable) and the byte offset at which the problem was detected.
package fault

import (
	"errors"
	"fmt"
)

// Error codes. They are stable strings so index files and logs can rely
// on them across releases.
const (
	CodeArg          = "invalid_argument"
	CodeOverflow     = "time_overflow"
	CodeBadContainer = "bad_container"
	CodeTruncated    = "truncated_sample"
	CodeZeroDuration = "zero_duration"
	CodeTimeRegress  = "timestamp_regression"
	CodeLimit        = "limit_exceeded"
	CodeUntrusted    = "untrusted_path"
	CodeFingerprint  = "fingerprint_mismatch"
	CodeState        = "corrupt_state"
	CodeCanceled     = "canceled"
	CodeTool         = "tool_failure"
	CodeIO           = "io_error"
)

// Error is the located error type shared by all subsystems.
type Error struct {
	Code    string `json:"code"`
	Path    string `json:"path,omitempty"`
	Track   int    `json:"track,omitempty"`
	Offset  int64  `json:"offset,omitempty"`
	Message string `json:"message"`
}

// Error implements the error interface.
func (e *Error) Error() string {
	s := e.Code
	if e.Path != "" {
		s += " at " + e.Path
	}
	if e.Track > 0 {
		s += fmt.Sprintf(" track=%d", e.Track)
	}
	if e.Offset >= 0 {
		s += fmt.Sprintf(" offset=%d", e.Offset)
	}
	return s + ": " + e.Message
}

// New builds an error with the given code and message.
func New(code, format string, args ...any) *Error {
	return &Error{Code: code, Offset: -1, Message: fmt.Sprintf(format, args...)}
}

// At annotates an error with file path, track number (0 if irrelevant)
// and byte offset (-1 if unknown). A nil error passes through untouched.
func At(err error, path string, track int, offset int64) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		// Preserve the original code; only fill missing location data.
		if e.Path == "" {
			e.Path = path
		}
		if e.Track == 0 {
			e.Track = track
		}
		if e.Offset < 0 {
			e.Offset = offset
		}
		return e
	}
	return &Error{Code: CodeIO, Path: path, Track: track, Offset: offset, Message: err.Error()}
}

// WithPath is a shorthand for location annotation without track data.
func WithPath(err error, path string) *Error {
	return At(err, path, 0, -1)
}

// CodeOf extracts the stable code from any error, falling back to
// CodeIO for errors that do not carry a fault.Error.
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return CodeIO
}
