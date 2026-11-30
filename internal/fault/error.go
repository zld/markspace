// Package fault defines the shared error type used by every avcheck
// subsystem. A fault always carries the processing stage, a stable reason,
// and the byte offset in the input file so that malformed media can be
// traced back to the exact source position.
package fault

import (
	"errors"
	"fmt"
)

// Stage identifies the subsystem in which a failure happened.
type Stage string

const (
	StageGenerate  Stage = "generate"
	StageParse     Stage = "parse"
	StageNormalize Stage = "normalize"
	StageAlign     Stage = "align"
	StageManifest  Stage = "manifest"
	StageVerify    Stage = "verify"
	StageCLI       Stage = "cli"
)

// Reason is a stable, machine readable failure classification.
type Reason string

const (
	ReasonInvalidArgument  Reason = "invalid_argument"
	ReasonIO               Reason = "io_error"
	ReasonTruncatedBox     Reason = "truncated_box"
	ReasonLengthOverflow   Reason = "length_overflow"
	ReasonInvalidTimescale Reason = "invalid_timescale"
	ReasonMissingBox       Reason = "missing_box"
	ReasonMissingMdat      Reason = "missing_mdat"
	ReasonSampleOutOfRange Reason = "sample_out_of_range"
	ReasonUnsupportedBox   Reason = "unsupported_box"
	ReasonSequenceGap      Reason = "sequence_gap"
	ReasonTfdtRegression   Reason = "tfdt_regression"
	ReasonMissingTfdt      Reason = "missing_tfdt"
	ReasonCorruptFragment  Reason = "corrupt_fragment"
	ReasonUnsupportedAudio Reason = "unsupported_channel_layout"
	ReasonAudioConflict    Reason = "channel_layout_conflict"
	ReasonSampleRate       Reason = "sample_rate_mismatch"
	ReasonInvalidColor     Reason = "invalid_color_metadata"
	ReasonColorConflict    Reason = "color_metadata_conflict"
	ReasonNoKeyframe       Reason = "no_common_keyframe"
	ReasonAlignment        Reason = "alignment_exceeded"
	ReasonAnchorMismatch   Reason = "rtp_anchor_mismatch"
	ReasonManifestMismatch Reason = "manifest_mismatch"
	ReasonUnrecoverable    Reason = "unrecoverable"
)

// Error is a stage-tagged, offset-aware failure.
type Error struct {
	Stage  Stage
	Reason Reason
	Offset int64
	Detail string
	Err    error
}

// New builds a fault with a formatted detail message.
func New(stage Stage, reason Reason, offset int64, format string, args ...any) *Error {
	return &Error{Stage: stage, Reason: reason, Offset: offset, Detail: fmt.Sprintf(format, args...)}
}

// Wrap attaches a stage, reason and offset to an existing error.
func Wrap(stage Stage, reason Reason, offset int64, err error) *Error {
	e := &Error{Stage: stage, Reason: reason, Offset: offset, Err: err}
	if err != nil {
		e.Detail = err.Error()
	}
	return e
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	msg := fmt.Sprintf("%s: %s", e.Stage, e.Reason)
	if e.Offset >= 0 {
		msg += fmt.Sprintf(" at byte %d", e.Offset)
	}
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	return msg
}

// Unwrap exposes the underlying cause to errors.Is/As.
func (e *Error) Unwrap() error { return e.Err }

// As extracts a *Error from an error chain.
func As(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// OffsetOf returns the recorded byte offset, when available.
func OffsetOf(err error) (int64, bool) {
	if e, ok := As(err); ok && e.Offset >= 0 {
		return e.Offset, true
	}
	return 0, false
}

// ReasonOf returns the recorded reason, when available.
func ReasonOf(err error) (Reason, bool) {
	if e, ok := As(err); ok {
		return e.Reason, true
	}
	return "", false
}
