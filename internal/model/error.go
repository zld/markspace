package model

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// Code is a stable machine-readable anomaly code. Codes are part of the
// report format and must not change meaning once shipped.
type Code string

const (
	// Scanner codes.
	CodeScanTruncated      Code = "SCAN_TRUNCATED_UNIT"
	CodeScanCorrupt        Code = "SCAN_CORRUPT_UNIT"
	CodeScanNoUnit         Code = "SCAN_NO_UNIT"
	CodeScanLimitExceeded  Code = "SCAN_LIMIT_EXCEEDED"
	CodeScanUnsupported    Code = "SCAN_UNSUPPORTED_CODEC"
	CodeScanResyncRecover  Code = "SCAN_RESYNC_RECOVERED"
	CodeScanTrailingBytes  Code = "SCAN_TRAILING_BYTES"
	CodeScanZeroLengthNalu Code = "SCAN_ZERO_LENGTH_NALU"

	// Index codes.
	CodeIndexOutOfRange   Code = "INDEX_RANGE_OUT_OF_BOUNDS"
	CodeIndexOrder        Code = "INDEX_ORDER_VIOLATION"
	CodeIndexDuplicate    Code = "INDEX_DUPLICATE_ENTRY"
	CodeIndexMissing      Code = "INDEX_MISSING_ENTRY"
	CodeIndexFrameType    Code = "INDEX_FRAME_TYPE_MISMATCH"
	CodeIndexNotKeyframe  Code = "INDEX_NO_KEYFRAME"
	CodeIndexSourceSeq    Code = "INDEX_SOURCE_SEQ_MISMATCH"
	CodeIndexSourceBytes  Code = "INDEX_SOURCE_BYTE_RANGE"
	CodeIndexConfigRecord Code = "INDEX_CONFIG_RECORD_INVALID"

	// Bundle / cue codes.
	CodeCueSubtitleDrift    Code = "CUE_SUBTITLE_DRIFT"
	CodeCueDialogueDrift    Code = "CUE_DIALOGUE_DRIFT"
	CodeCueSoundDrift       Code = "CUE_SOUND_DRIFT"
	CodeCueMissing          Code = "CUE_MISSING_TRACK"
	CodeCueDuplicate        Code = "CUE_DUPLICATE_TRACK"
	CodeCueOverlap          Code = "CUE_TRACK_OVERLAP"
	CodeCueLanguageMismatch Code = "CUE_LANGUAGE_MISMATCH"
	CodeCueInvalidInterval  Code = "CUE_INVALID_INTERVAL"

	// Transaction codes.
	CodeTxnInputChanged    Code = "TXN_INPUT_DIGEST_CHANGED"
	CodeTxnJournalMismatch Code = "TXN_JOURNAL_MISMATCH"
	CodeTxnCorrupt         Code = "TXN_JOURNAL_CORRUPT"
	CodeTxnRollback        Code = "TXN_ROLLED_BACK"
	CodeTxnCommitRecovered Code = "TXN_COMMIT_RECOVERED"
	CodeTxnCommitRefused   Code = "TXN_COMMIT_REFUSED"
	CodeTxnNoPending       Code = "TXN_NO_PENDING"

	// Input codes.
	CodeInputDigest Code = "INPUT_DIGEST"
)

// Severity ranks how a code affects deliverability.
type Severity int

const (
	SeverityInfo Severity = iota
	SeverityWarning
	SeverityError
)

func (s Severity) String() string {
	switch s {
	case SeverityInfo:
		return "info"
	case SeverityWarning:
		return "warn"
	case SeverityError:
		return "error"
	default:
		return fmt.Sprintf("severity(%d)", int(s))
	}
}

// codeSeverity maps every declared code to a fixed severity. Unknown codes
// default to error so that a new code can never silently look benign.
var codeSeverity = map[Code]Severity{
	CodeScanResyncRecover:  SeverityInfo,
	CodeScanTrailingBytes:  SeverityWarning,
	CodeScanZeroLengthNalu: SeverityWarning,
	CodeIndexNotKeyframe:   SeverityWarning,
	CodeTxnRollback:        SeverityInfo,
	CodeTxnCommitRecovered: SeverityInfo,
	CodeTxnNoPending:       SeverityInfo,
	CodeInputDigest:        SeverityInfo,
}

// SeverityFor returns the fixed severity of a code.
func SeverityFor(c Code) Severity {
	if s, ok := codeSeverity[c]; ok {
		return s
	}
	return SeverityError
}

// Error is the single structured error shared by all subsystems. Every field
// except Detail participates in the stable digest.
type Error struct {
	Code     Code       `json:"code"`
	Severity Severity   `json:"-"`
	Stage    string     `json:"stage"`
	Subject  string     `json:"subject"`
	Time     *Interval  `json:"time,omitempty"`
	Timebase int64      `json:"timebase,omitempty"`
	Bytes    *ByteRange `json:"bytes,omitempty"`
	// FailAt is the exact failed byte or tick position, when known.
	FailAt int64 `json:"fail_at"`
	// FailKind says whether FailAt is "byte" or "tick"; empty when unknown.
	FailKind string `json:"fail_kind,omitempty"`
	// TimeDeviation and ByteDeviation are integer deltas from the configured
	// expectation, never accumulated floats.
	TimeDeviation int64  `json:"time_deviation"`
	ByteDeviation int64  `json:"byte_deviation"`
	Detail        string `json:"detail,omitempty"`
}

// NewError builds an Error with severity derived from its code.
func NewError(code Code, stage, subject string) *Error {
	return &Error{Code: code, Severity: SeverityFor(code), Stage: stage, Subject: subject}
}

// WithTime attaches an interval and its timebase.
func (e *Error) WithTime(tb int64, iv Interval) *Error {
	e.Time = &iv
	e.Timebase = tb
	return e
}

// WithBytes attaches a byte range.
func (e *Error) WithBytes(br ByteRange) *Error {
	e.Bytes = &br
	return e
}

// WithFailByte records an exact failing byte offset.
func (e *Error) WithFailByte(off int64) *Error {
	e.FailAt, e.FailKind = off, "byte"
	return e
}

// WithFailTick records an exact failing tick.
func (e *Error) WithFailTick(t int64) *Error {
	e.FailAt, e.FailKind = t, "tick"
	return e
}

// WithDeviations records integer time and byte deviations.
func (e *Error) WithDeviations(timeTicks, byteDelta int64) *Error {
	e.TimeDeviation, e.ByteDeviation = timeTicks, byteDelta
	return e
}

// WithDetail attaches a human explanation that does not affect the digest.
func (e *Error) WithDetail(format string, args ...any) *Error {
	e.Detail = fmt.Sprintf(format, args...)
	return e
}

// Error implements error.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString(string(e.Code))
	if e.Subject != "" {
		b.WriteString(" ")
		b.WriteString(e.Subject)
	}
	if e.Bytes != nil {
		fmt.Fprintf(&b, " bytes=%s", e.Bytes)
	}
	if e.Time != nil {
		fmt.Fprintf(&b, " time=%s", e.Time)
	}
	if e.FailKind != "" {
		fmt.Fprintf(&b, " fail_%s=%d", e.FailKind, e.FailAt)
	}
	if e.Detail != "" {
		b.WriteString(": ")
		b.WriteString(e.Detail)
	}
	return b.String()
}

// DigestInput is the canonical, digest-relevant projection of an Error. It
// deliberately excludes Detail so that wording tweaks do not change reports.
func (e *Error) DigestInput() string {
	var b strings.Builder
	fmt.Fprintf(&b, "code=%s\nstage=%s\nsubject=%s\n", e.Code, e.Stage, e.Subject)
	if e.Time != nil {
		fmt.Fprintf(&b, "time=%d:%d@%d\n", e.Time.Start, e.Time.End, e.Timebase)
	} else {
		b.WriteString("time=-\n")
	}
	if e.Bytes != nil {
		fmt.Fprintf(&b, "bytes=%d:%d\n", e.Bytes.Start, e.Bytes.End)
	} else {
		b.WriteString("bytes=-\n")
	}
	fmt.Fprintf(&b, "fail=%s:%d\ndev=%d:%d\n", e.FailKind, e.FailAt, e.TimeDeviation, e.ByteDeviation)
	return b.String()
}

// Digest is the SHA-256 of the stable projection.
func (e *Error) Digest() string {
	sum := sha256.Sum256([]byte(e.DigestInput()))
	return hex.EncodeToString(sum[:])
}

// SortErrors puts findings in a deterministic order: stage, code, byte start,
// time start, subject.
func SortErrors(errs []*Error) {
	sort.SliceStable(errs, func(i, j int) bool {
		a, b := errs[i], errs[j]
		if a.Stage != b.Stage {
			return a.Stage < b.Stage
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if byteStart(a) != byteStart(b) {
			return byteStart(a) < byteStart(b)
		}
		if timeStart(a) != timeStart(b) {
			return timeStart(a) < timeStart(b)
		}
		return a.Subject < b.Subject
	})
}

func byteStart(e *Error) int64 {
	if e.Bytes == nil {
		return -1
	}
	return e.Bytes.Start
}

func timeStart(e *Error) int64 {
	if e.Time == nil {
		return -1
	}
	return int64(e.Time.Start)
}

// CountBySeverity tallies findings. The result keys are always present.
func CountBySeverity(errs []*Error) map[Severity]int {
	counts := map[Severity]int{SeverityInfo: 0, SeverityWarning: 0, SeverityError: 0}
	for _, e := range errs {
		counts[e.Severity]++
	}
	return counts
}

// HasError reports whether any finding is severity error or above.
func HasError(errs []*Error) bool {
	for _, e := range errs {
		if e.Severity >= SeverityError {
			return true
		}
	}
	return false
}
