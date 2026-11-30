package archive

import (
	"fmt"
	"sort"
	"strings"
)

// Stage identifies the processing phase in which an anomaly was observed.
type Stage string

const (
	StageScan      Stage = "scan"
	StageValidate  Stage = "validate"
	StageRestore   Stage = "restore"
	StageSummarize Stage = "summarize"
)

// ErrorCode is a stable machine-readable code. Codes are part of the manifest
// contract and must not be renamed casually.
type ErrorCode string

const (
	CodeBadVINT            ErrorCode = "EBML_BAD_VINT"
	CodeOutOfBounds        ErrorCode = "EBML_OUT_OF_BOUNDS"
	CodeTruncatedHeader    ErrorCode = "EBML_TRUNCATED_HEADER"
	CodeTruncatedBlock     ErrorCode = "EBML_TRUNCATED_BLOCK"
	CodeUnknownSize        ErrorCode = "EBML_SIZE_UNDETERMINED"
	CodeElementTooLarge    ErrorCode = "EBML_ELEMENT_TOO_LARGE"
	CodeBadBlock           ErrorCode = "MATROSKA_BAD_BLOCK"
	CodeBadClock           ErrorCode = "MATROSKA_BAD_CLOCK"
	CodeClockOverflow      ErrorCode = "MATROSKA_CLOCK_OVERFLOW"
	CodeLacingUnsupported  ErrorCode = "MATROSKA_LACING_UNSUPPORTED"
	CodeBadCodecPrivate    ErrorCode = "CODEC_BAD_PRIVATE"
	CodeChecksumMismatch   ErrorCode = "CHECKSUM_MISMATCH"
	CodeRTPMalformed       ErrorCode = "RTP_MALFORMED"
	CodeRTPMissingBurst    ErrorCode = "RTP_MISSING_BURST"
	CodeBudgetDeferred     ErrorCode = "BUDGET_DEFERRED"
	CodeCheckpointMismatch ErrorCode = "STATE_CHECKPOINT_MISMATCH"
	CodeInputChanged       ErrorCode = "STATE_INPUT_CHANGED"
)

// Interval is a half-open nanosecond range [Start, End). Start == End is used
// for a point event that has no reliable time span.
type Interval struct {
	Start int64 `json:"start_ns"`
	End   int64 `json:"end_ns"`
}

func (i Interval) Empty() bool { return i.End <= i.Start }

// AnomalyError is shared by every subsystem. It deliberately carries both the
// physical location (file offset) and the logical location (track and time).
type AnomalyError struct {
	Code        ErrorCode `json:"code"`
	Stage       Stage     `json:"stage"`
	Part        string    `json:"part"`
	Track       uint64    `json:"track,omitempty"`
	Offset      int64     `json:"offset"`
	Interval    Interval  `json:"interval"`
	Source      string    `json:"source"`
	Message     string    `json:"message"`
	Expected    string    `json:"expected,omitempty"`
	Actual      string    `json:"actual,omitempty"`
	Recoverable bool      `json:"recoverable"`
}

func (e *AnomalyError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s stage=%s part=%s offset=%d", e.Code, e.Stage, e.Part, e.Offset)
	if e.Track != 0 {
		fmt.Fprintf(&b, " track=%d", e.Track)
	}
	if !e.Interval.Empty() {
		fmt.Fprintf(&b, " interval=[%d,%d)", e.Interval.Start, e.Interval.End)
	}
	if e.Message != "" {
		fmt.Fprintf(&b, ": %s", e.Message)
	}
	return b.String()
}

func newAnomaly(code ErrorCode, stage Stage, part string, offset int64, source string) AnomalyError {
	return AnomalyError{
		Code: code, Stage: stage, Part: part, Offset: offset, Source: source,
	}
}

// SortAnomalies gives all anomaly consumers one canonical ordering.
func SortAnomalies(as []AnomalyError) {
	sort.SliceStable(as, func(i, j int) bool {
		a, b := as[i], as[j]
		if a.Part != b.Part {
			return a.Part < b.Part
		}
		if a.Interval.Start != b.Interval.Start {
			return a.Interval.Start < b.Interval.Start
		}
		if a.Interval.End != b.Interval.End {
			return a.Interval.End < b.Interval.End
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		return a.Offset < b.Offset
	})
}
