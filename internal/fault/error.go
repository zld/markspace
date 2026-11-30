// Package fault defines the unified structured error model shared by all
// subsystems. Every integrity failure carries the pipeline stage, the source
// file, the first locatable raw byte offset and (when known) the end of the
// anomalous range, so a regression run never skips bad input silently.
package fault

import "fmt"

// Code classifies failures. CodeNone (0) means success; every other code is
// non-zero and stable across runs so results can be replayed and compared.
type Code int

const (
	CodeNone Code = iota
	CodeBoxBound
	CodeTruncated
	CodeTimebase
	CodeSampleBound
	CodeManifest
	CodeDigest
	CodeFragment
	CodeRTP
	CodeCache
	CodeCheckpoint
	CodeInternal
)

func (c Code) String() string {
	switch c {
	case CodeNone:
		return "none"
	case CodeBoxBound:
		return "box_bound"
	case CodeTruncated:
		return "truncated"
	case CodeTimebase:
		return "timebase"
	case CodeSampleBound:
		return "sample_bound"
	case CodeManifest:
		return "manifest"
	case CodeDigest:
		return "digest"
	case CodeFragment:
		return "fragment"
	case CodeRTP:
		return "rtp"
	case CodeCache:
		return "cache"
	case CodeCheckpoint:
		return "checkpoint"
	default:
		return "internal"
	}
}

// Error is a structured, locatable failure.
type Error struct {
	Code   Code
	Stage  string // pipeline stage that raised the error
	Track  uint32 // track id, 0 when not track-scoped
	Source string // source file the bytes were read from
	Offset int64  // first locatable raw byte offset, -1 when not applicable
	End    int64  // exclusive end of the anomalous range, -1 when unknown
	Msg    string
}

func (e *Error) Error() string {
	return fmt.Sprintf("stage=%s code=%s source=%s offset=%d end=%d track=%d: %s",
		e.Stage, e.Code, e.Source, e.Offset, e.End, e.Track, e.Msg)
}

// ExitCode maps failures to process exit codes: 2 for input integrity
// failures, 1 for argument or internal errors.
func (e *Error) ExitCode() int {
	switch e.Code {
	case CodeBoxBound, CodeTruncated, CodeTimebase, CodeSampleBound,
		CodeManifest, CodeDigest, CodeFragment, CodeRTP:
		return 2
	default:
		return 1
	}
}

// New builds an Error with a formatted message. End defaults to -1.
func New(code Code, stage, source string, offset int64, format string, args ...any) *Error {
	return &Error{Code: code, Stage: stage, Source: source, Offset: offset, End: -1,
		Msg: fmt.Sprintf(format, args...)}
}

// WithRange returns a copy of e carrying the anomalous range [offset, end).
func (e *Error) WithRange(offset, end int64) *Error {
	c := *e
	c.Offset, c.End = offset, end
	return &c
}

// WithTrack returns a copy of e scoped to a track.
func (e *Error) WithTrack(track uint32) *Error {
	c := *e
	c.Track = track
	return &c
}

// AsError converts an arbitrary error to *Error, wrapping unknown errors as
// CodeInternal at offset -1.
func AsError(stage string, err error) *Error {
	if err == nil {
		return nil
	}
	if fe, ok := err.(*Error); ok {
		return fe
	}
	return &Error{Code: CodeInternal, Stage: stage, Offset: -1, End: -1, Msg: err.Error()}
}
