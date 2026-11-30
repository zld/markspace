// Package core holds the shared error model and rational timebase used by
// every regress module. Errors carry a stable code, a processing phase, the
// affected track and the byte offset of the input record that triggered them.
package core

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Code is a stable, machine-readable error or finding identifier. Values are
// part of the CLI contract and must not be renamed.
type Code string

const (
	CodeIO                    Code = "IO_ERROR"
	CodeParamInvalid          Code = "PARAM_INVALID"
	CodeRecordTruncatedHeader Code = "RECORD_TRUNCATED_HEADER"
	CodeRecordTruncatedBody   Code = "RECORD_TRUNCATED_BODY"
	CodeRecordLengthInvalid   Code = "RECORD_LENGTH_INVALID"
	CodeRecordTypeInvalid     Code = "RECORD_TYPE_INVALID"
	CodePacketInvalid         Code = "PACKET_INVALID"
	CodeTimebaseInvalid       Code = "TIMEBASE_INVALID"
	CodeTimeOverflow          Code = "TIME_OVERFLOW"
	CodeRTCPInvalid           Code = "RTCP_INVALID"
	CodeRTCPUnassociated      Code = "RTCP_UNASSOCIATED"
	CodeNegativeDuration      Code = "NEGATIVE_DURATION"
	CodeSampleOutOfRange      Code = "SAMPLE_OUT_OF_RANGE"
	CodeManifestInvalid       Code = "MANIFEST_INVALID"
	CodeFragmentInvalid       Code = "FRAGMENT_INVALID"
	CodeIndexTruncated        Code = "INDEX_TRUNCATED"
	CodeIndexCorrupt          Code = "INDEX_CORRUPT"
	CodeCheckpointCorrupt     Code = "CHECKPOINT_CORRUPT"
	CodeInterrupted           Code = "INTERRUPTED"
	CodeBoundaryDeviation     Code = "BOUNDARY_DEVIATION"
	CodeKeyframeMissing       Code = "KEYFRAME_MISSING"
	CodeConstraintUnsatisfied Code = "CONSTRAINT_UNSATISFIED"
	CodeIntegrityMismatch     Code = "INTEGRITY_MISMATCH"
	CodeBatch                 Code = "BATCH_ERROR"
)

// Phase names the processing stage that produced an error or finding.
type Phase string

const (
	PhaseClock      Phase = "clock"
	PhaseRecord     Phase = "record"
	PhaseReorder    Phase = "reorder"
	PhaseRTCP       Phase = "rtcp"
	PhaseTimeline   Phase = "timeline"
	PhaseManifest   Phase = "manifest"
	PhaseFragment   Phase = "fragment"
	PhaseConfig     Phase = "config"
	PhaseCheckpoint Phase = "checkpoint"
	PhaseBatch      Phase = "batch"
	PhaseCLI        Phase = "cli"
)

// Severity ranks non-fatal findings; fatal problems use *Error instead.
type Severity int

const (
	SeverityInfo Severity = iota
	SeverityWarn
	SeverityError
)

func (s Severity) String() string {
	switch s {
	case SeverityInfo:
		return "info"
	case SeverityWarn:
		return "warn"
	case SeverityError:
		return "error"
	default:
		return "unknown"
	}
}

// Error is the common fatal error type. Offset is -1 when no input record is
// associated with the failure.
type Error struct {
	Code   Code
	Phase  Phase
	Track  string
	Offset int64
	Detail string
	Err    error
}

// NewError builds an *Error with an unset offset.
func NewError(code Code, phase Phase, format string, args ...any) *Error {
	return &Error{Code: code, Phase: phase, Offset: -1, Detail: fmt.Sprintf(format, args...)}
}

// Wrap builds an *Error around a cause.
func Wrap(code Code, phase Phase, cause error, format string, args ...any) *Error {
	return &Error{Code: code, Phase: phase, Offset: -1, Detail: fmt.Sprintf(format, args...), Err: cause}
}

// WithTrack returns a copy with the track attached.
func (e *Error) WithTrack(track string) *Error {
	c := *e
	c.Track = track
	return &c
}

// WithOffset returns a copy with the input record offset attached.
func (e *Error) WithOffset(offset int64) *Error {
	c := *e
	c.Offset = offset
	return &c
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString(string(e.Code))
	b.WriteString("[")
	b.WriteString(string(e.Phase))
	b.WriteString("]")
	if e.Track != "" {
		b.WriteString(" track=")
		b.WriteString(e.Track)
	}
	if e.Offset >= 0 {
		fmt.Fprintf(&b, " offset=%d", e.Offset)
	}
	if e.Detail != "" {
		b.WriteString(": ")
		b.WriteString(e.Detail)
	}
	if e.Err != nil {
		b.WriteString(": ")
		b.WriteString(e.Err.Error())
	}
	return b.String()
}

func (e *Error) Unwrap() error { return e.Err }

// Is matches errors by stable code so callers can test with errors.Is.
func (e *Error) Is(target error) bool {
	var t *Error
	if !errors.As(target, &t) {
		return false
	}
	return t.Code == e.Code
}

// CodeOf extracts the stable code of err, or "" when err is not a core.Error.
func CodeOf(err error) Code {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// OffsetOf extracts the input record offset, or -1.
func OffsetOf(err error) int64 {
	var e *Error
	if errors.As(err, &e) {
		return e.Offset
	}
	return -1
}

// ExitCode maps an error to the process exit status contract:
// 0 success, 1 business difference, 2 malformed input or parameter error.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	switch CodeOf(err) {
	case CodeParamInvalid, CodeIO,
		CodeRecordTruncatedHeader, CodeRecordTruncatedBody, CodeRecordLengthInvalid, CodeRecordTypeInvalid,
		CodePacketInvalid, CodeTimebaseInvalid, CodeTimeOverflow,
		CodeRTCPInvalid, CodeIndexTruncated, CodeIndexCorrupt:
		return 2
	case CodeRTCPUnassociated, CodeNegativeDuration, CodeSampleOutOfRange, CodeManifestInvalid,
		CodeFragmentInvalid, CodeCheckpointCorrupt, CodeInterrupted, CodeBoundaryDeviation,
		CodeKeyframeMissing, CodeConstraintUnsatisfied, CodeIntegrityMismatch:
		return 1
	default:
		return 1
	}
}

// Finding is a non-fatal observation. Findings are sorted before reporting so
// that identical inputs always produce identical output.
type Finding struct {
	Code     Code
	Phase    Phase
	Track    string
	Offset   int64
	Detail   string
	Severity Severity
}

// NewFinding builds a finding with an unset offset.
func NewFinding(code Code, phase Phase, severity Severity, format string, args ...any) Finding {
	return Finding{Code: code, Phase: phase, Offset: -1, Severity: severity, Detail: fmt.Sprintf(format, args...)}
}

func (f Finding) WithTrack(track string) Finding { f.Track = track; return f }
func (f Finding) WithOffset(offset int64) Finding { f.Offset = offset; return f }

func (f Finding) String() string {
	var b strings.Builder
	b.WriteString(string(f.Code))
	b.WriteString("[")
	b.WriteString(string(f.Phase))
	b.WriteString("]")
	if f.Track != "" {
		b.WriteString(" track=")
		b.WriteString(f.Track)
	}
	if f.Offset >= 0 {
		fmt.Fprintf(&b, " offset=%d", f.Offset)
	}
	if f.Detail != "" {
		b.WriteString(": ")
		b.WriteString(f.Detail)
	}
	return b.String()
}

// SortFindings orders findings deterministically by code, track, offset,
// phase and detail.
func SortFindings(fs []Finding) {
	sort.SliceStable(fs, func(i, j int) bool {
		a, b := fs[i], fs[j]
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.Track != b.Track {
			return a.Track < b.Track
		}
		if a.Offset != b.Offset {
			return a.Offset < b.Offset
		}
		if a.Phase != b.Phase {
			return a.Phase < b.Phase
		}
		return a.Detail < b.Detail
	})
}

// Equal reports whether two rational clock rates are the same value.
func (r Rational) Equal(o Rational) bool {
	return r.Reduced() == o.Reduced()
}
