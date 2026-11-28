package clock

import (
	"errors"
	"fmt"
)

// Stable error codes shared by every module. These string values are part of
// the CLI contract and must not change between releases.
const (
	CodeBadTimecode    = "E_BAD_TIMECODE"
	CodeBadRate        = "E_BAD_RATE"
	CodeFieldRange     = "E_FIELD_RANGE"
	CodeDropFrame      = "E_DROPFRAME_LABEL"
	CodeNegative       = "E_NEGATIVE_TIME"
	CodeOverflow       = "E_TIME_OVERFLOW"
	CodeTruncated      = "E_TRUNCATED"
	CodeBadOffset      = "E_BAD_OFFSET"
	CodeSubtitle       = "E_SUBTITLE_FORMAT"
	CodeCueRange       = "E_CUE_RANGE"
	CodeCueOutOfRange  = "E_CUE_OUT_OF_RANGE"
	CodeMP4Box         = "E_MP4_BOX"
	CodeMP4Structure   = "E_MP4_STRUCTURE"
	CodeRTPSec         = "E_RTP_SEQUENCE"
	CodeRTPTimestamp   = "E_RTP_TIMESTAMP"
	CodeCacheSource    = "E_CACHE_SOURCE_MISMATCH"
	CodeCacheDigest    = "E_CACHE_DIGEST_MISMATCH"
	CodeCheckpoint     = "E_CHECKPOINT_CORRUPT"
	CodeCheckpointMiss = "E_CHECKPOINT_MISSING"
	CodeInterrupted    = "E_INTERRUPTED"
	CodeRecovery       = "E_RECOVERY_FAILED"
	CodeRollback       = "E_ROLLBACK_FAILED"
	CodePriority       = "E_PRIORITY_REQUIRED"
	CodeManifest       = "E_MANIFEST"
	CodeInput          = "E_INPUT"
)

// Sentinel errors carry a stable code via errors.Is.
var (
	ErrBadTimecode       = errors.New(CodeBadTimecode)
	ErrBadRate           = errors.New(CodeBadRate)
	ErrFieldRange        = errors.New(CodeFieldRange)
	ErrDropFrame         = errors.New(CodeDropFrame)
	ErrNegative          = errors.New(CodeNegative)
	ErrOverflow          = errors.New(CodeOverflow)
	ErrTruncated         = errors.New(CodeTruncated)
	ErrBadOffset         = errors.New(CodeBadOffset)
	ErrSubtitle          = errors.New(CodeSubtitle)
	ErrCueRange          = errors.New(CodeCueRange)
	ErrCueOutOfRange     = errors.New(CodeCueOutOfRange)
	ErrMP4Box            = errors.New(CodeMP4Box)
	ErrMP4Structure      = errors.New(CodeMP4Structure)
	ErrRTPSec            = errors.New(CodeRTPSec)
	ErrRTPTimestamp      = errors.New(CodeRTPTimestamp)
	ErrCacheSource       = errors.New(CodeCacheSource)
	ErrCacheDigest       = errors.New(CodeCacheDigest)
	ErrCheckpoint        = errors.New(CodeCheckpoint)
	ErrCheckpointMissing = errors.New(CodeCheckpointMiss)
	ErrInterrupted       = errors.New(CodeInterrupted)
	ErrRecovery          = errors.New(CodeRecovery)
	ErrRollback          = errors.New(CodeRollback)
	ErrPriority          = errors.New(CodePriority)
	ErrManifest          = errors.New(CodeManifest)
	ErrInput             = errors.New(CodeInput)
)

// Error is the concrete coded error returned by clock helpers. Multiple
// sentinel causes are preserved so errors.Is works for every cause.
type Error struct {
	Code   string
	Offset int64 // byte offset in the original source, -1 when unknown
	Line   int   // 1-based line number, 0 when unknown
	Detail string
	Causes []error
}

func (e *Error) Error() string {
	s := e.Code
	if e.Offset >= 0 {
		s = fmt.Sprintf("%s offset=%d", s, e.Offset)
	}
	if e.Line > 0 {
		s = fmt.Sprintf("%s line=%d", s, e.Line)
	}
	if e.Detail != "" {
		s += ": " + e.Detail
	}
	return s
}

// Unwrap exposes all sentinel causes.
func (e *Error) Unwrap() []error { return e.Causes }

// New builds a coded error with one sentinel cause.
func New(code string, cause error, detail string) *Error {
	e := &Error{Code: code, Offset: -1, Detail: detail}
	if cause != nil {
		e.Causes = append(e.Causes, cause)
	}
	return e
}

// At attaches a byte offset and 1-based line to a coded error.
func At(code string, cause error, offset int64, line int, detail string) *Error {
	e := New(code, cause, detail)
	e.Offset = offset
	e.Line = line
	return e
}

// Wrap converts a generic error into a coded one while preserving errors.Is.
func Wrap(code string, err error) *Error {
	e := &Error{Code: code, Offset: -1}
	if err != nil {
		e.Causes = append(e.Causes, err)
		var ce *Error
		if errors.As(err, &ce) {
			e.Detail = ce.Detail
			e.Offset = ce.Offset
			e.Line = ce.Line
		}
	}
	return e
}

// CodeOf extracts the stable error code from any error.
func CodeOf(err error) string {
	if err == nil {
		return ""
	}
	var ce *Error
	if errors.As(err, &ce) {
		return ce.Code
	}
	return ""
}

// OffsetOf extracts a source byte offset, or -1 when not present.
func OffsetOf(err error) int64 {
	var ce *Error
	if errors.As(err, &ce) {
		return ce.Offset
	}
	return -1
}

// LineOf extracts a 1-based source line, or 0 when not present.
func LineOf(err error) int {
	var ce *Error
	if errors.As(err, &ce) {
		return ce.Line
	}
	return 0
}
