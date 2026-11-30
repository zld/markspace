// Package errors defines the structured error model shared by every
// subsystem. Every error retains the original source, byte offset, pipeline
// stage and a machine-readable reason so that timeline entries and reports
// can trace back to the raw record.
package errors

import "fmt"

// Stage identifies the pipeline phase that produced an error.
type Stage string

const (
	StageIngest  Stage = "ingest"
	StageRTP     Stage = "rtp"
	StageRepair  Stage = "repair"
	StageMP4     Stage = "mp4"
	StageIndex   Stage = "index"
	StageBatch   Stage = "batch"
	StageReport  Stage = "report"
	StageFixture Stage = "fixture"
)

// Reason is a stable, machine-readable error code.
type Reason string

const (
	ReasonMalformedLine  Reason = "malformed_line"
	ReasonBadChecksum    Reason = "bad_checksum"
	ReasonDuplicate      Reason = "duplicate_packet"
	ReasonGap            Reason = "sequence_gap"
	ReasonWrap           Reason = "sequence_wrap"
	ReasonSourceSwitch   Reason = "source_switch"
	ReasonClockRewind    Reason = "clock_rewind"
	ReasonInvalidTrack   Reason = "invalid_track"
	ReasonInvalidSample  Reason = "invalid_sample"
	ReasonOutOfRange     Reason = "out_of_range"
	ReasonInvalidBox     Reason = "invalid_box"
	ReasonIO             Reason = "io_failure"
	ReasonCheckpoint     Reason = "checkpoint_failure"
	ReasonInterrupted    Reason = "interrupted"
	ReasonUnsupported    Reason = "unsupported"
)

// Error is the structured error type carried across the pipeline.
type Error struct {
	Source string // logical source name (events file, trace file, index path)
	Offset int64  // byte offset into the original record, -1 when unknown
	Stage  Stage
	Reason Reason
	Msg    string
	Cause  error
}

// New builds a structured error. Use offset -1 when no byte offset applies.
func New(stage Stage, reason Reason, source string, offset int64, msg string) *Error {
	return &Error{Stage: stage, Reason: reason, Source: source, Offset: offset, Msg: msg}
}

// Wrap attaches structured context to an existing error.
func Wrap(stage Stage, reason Reason, source string, offset int64, msg string, cause error) *Error {
	return &Error{Stage: stage, Reason: reason, Source: source, Offset: offset, Msg: msg, Cause: cause}
}

func (e *Error) Error() string {
	off := "?"
	if e.Offset >= 0 {
		off = fmt.Sprintf("%d", e.Offset)
	}
	s := fmt.Sprintf("[%s/%s] %s@offset %s: %s", e.Stage, e.Reason, e.Source, off, e.Msg)
	if e.Cause != nil {
		s += ": " + e.Cause.Error()
	}
	return s
}

// Unwrap exposes the cause to errors.Is/errors.As.
func (e *Error) Unwrap() error { return e.Cause }

// ExitCode classifies an error into the process exit codes required by the
// acceptance adapter: 0 ok, 2 corrupt input, 3 local IO/checksum failure,
// 4 interrupted with a saved checkpoint.
type ExitCode int

const (
	ExitOK             ExitCode = 0
	ExitCorruptInput   ExitCode = 2
	ExitLocalFailure   ExitCode = 3
	ExitInterrupted    ExitCode = 4
)

// CodeOf maps an error reason to its process exit code. nil means success.
func CodeOf(err error) ExitCode {
	if err == nil {
		return ExitOK
	}
	e, ok := err.(*Error)
	if !ok {
		return ExitLocalFailure
	}
	switch e.Reason {
	case ReasonInterrupted:
		return ExitInterrupted
	case ReasonIO, ReasonCheckpoint, ReasonBadChecksum:
		return ExitLocalFailure
	default:
		return ExitCorruptInput
	}
}
