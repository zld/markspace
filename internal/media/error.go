package media

import "errors"

// Processing stages. Every structured error records the stage that raised it so
// a failure can always be traced back to a concrete pipeline phase.
const (
	StageParse     = "parse"     // container / RTP demultiplexing
	StageTransform = "transform" // timeline mapping, reorder and recovery
	StageVerify    = "verify"    // output/input reconciliation
	StageRemux     = "remux"     // lossless container writing
)

// Stable error codes. These strings are part of the acceptance contract and
// must never be silently swallowed.
const (
	CodeTruncatedBox     = "TRUNCATED_BOX"
	CodeBadOffset        = "BAD_OFFSET"
	CodeUnsupportedTrack = "UNSUPPORTED_TRACK"
	CodeCorruptHeader    = "CORRUPT_HEADER"
	CodeDuplicatePacket  = "RTP_DUPLICATE_REJECTED"
	CodeLatePacket       = "RTP_LATE_OUTSIDE_WINDOW"
	CodeBurstLoss        = "RTP_BURST_LOSS"
	CodeUnrecoverableGap = "UNRECOVERABLE_GAP"
	CodeConfigMismatch   = "CODEC_CONFIG_UNMAINTAINABLE"
	CodeOverflow         = "INTEGER_OVERFLOW"
	CodeLimitExceeded    = "LIMIT_EXCEEDED"
	CodeDigestMismatch   = "DIGEST_MISMATCH"
)

// ErrOverflow is the sentinel wrapped by every integer-overflow failure.
var ErrOverflow = errors.New("integer overflow")

// Error carries a machine-readable code together with the exact source byte
// offset and optional track identifier where the problem was observed. It
// implements Unwrap so errors.Is/As keep working across subsystem boundaries.
type Error struct {
	Stage   string // one of the Stage* constants
	Code    string // one of the Code* constants
	TrackID uint32 // 0 when not track-scoped
	Offset  int64  // source byte/packet offset, -1 when unknown
	Detail  string
	Cause   error
}

func (e *Error) Error() string {
	msg := e.Stage + "/" + e.Code
	if e.TrackID != 0 {
		msg += " track=" + itoa(e.TrackID)
	}
	if e.Offset >= 0 {
		msg += " offset=" + itoa(uint32(e.Offset))
	}
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	if e.Cause != nil {
		msg += " (" + e.Cause.Error() + ")"
	}
	return msg
}

// Unwrap exposes the underlying cause.
func (e *Error) Unwrap() error { return e.Cause }

// NewError builds a structured media error with an unknown offset (-1).
func NewError(stage, code, detail string) *Error {
	return &Error{Stage: stage, Code: code, Offset: -1, Detail: detail}
}

// NewErrorAt builds a structured error pinned to a source byte offset.
func NewErrorAt(stage, code string, trackID uint32, offset int64, detail string) *Error {
	return &Error{Stage: stage, Code: code, TrackID: trackID, Offset: offset, Detail: detail}
}

// Wrap annotates an arbitrary error while preserving offset/stage metadata.
func Wrap(stage, code string, trackID uint32, offset int64, cause error) *Error {
	return &Error{Stage: stage, Code: code, TrackID: trackID, Offset: offset, Cause: cause}
}

// AsError extracts a *media.Error from any error chain, returning nil if absent.
func AsError(err error) *Error {
	var me *Error
	if errors.As(err, &me) {
		return me
	}
	return nil
}

func itoa[T ~uint32 | ~int64](v T) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	var u uint64
	if neg {
		u = uint64(-v)
	} else {
		u = uint64(v)
	}
	var buf [20]byte
	i := len(buf)
	for u > 0 {
		i--
		buf[i] = byte('0' + u%10)
		u /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
