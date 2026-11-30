package clock

import (
	"errors"
	"fmt"
)

// ErrKind classifies timeline failures. The kinds are stable strings so they
// can be asserted across modules and surfaced in terminal output.
type ErrKind string

const (
	ErrTruncated     ErrKind = "truncated"
	ErrBackward      ErrKind = "backward"
	ErrOverflow      ErrKind = "overflow"
	ErrDiscontinuity ErrKind = "discontinuity"
	ErrTrack         ErrKind = "track"
	ErrEmpty         ErrKind = "empty"
	ErrLimit         ErrKind = "limit"
	ErrVerify        ErrKind = "verify"
)

// Error is a structured timeline error. It always carries the track ID and,
// when the failure concerns a particular sample, that sample index and the
// raw timeline offset involved.
type Error struct {
	Kind    ErrKind `json:"kind"`
	TrackID uint32  `json:"track_id"`
	Sample  int     `json:"sample"`
	Offset  int64   `json:"offset_ns"`
	Detail  string  `json:"detail"`
	Err     error   `json:"-"`
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("clock %s: track=%d sample=%d offset_ns=%d", e.Kind, e.TrackID, e.Sample, e.Offset)
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

func (e *Error) Unwrap() error { return e.Err }

// Is lets errors.Is match on the structured kind regardless of payload.
func (e *Error) Is(target error) bool {
	if target == nil {
		return false
	}
	if err, ok := target.(*Error); ok {
		return err.Kind == e.Kind
	}
	return false
}

// NewError builds a structured timeline error.
func NewError(kind ErrKind, track uint32, sample int, offset int64, detail string) *Error {
	return &Error{Kind: kind, TrackID: track, Sample: sample, Offset: offset, Detail: detail}
}

// HasKind reports whether err is (or wraps) a structured error of kind k.
func HasKind(err error, k ErrKind) bool {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind == k
	}
	return false
}

// AsError extracts the first structured error in the chain.
func AsError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}
