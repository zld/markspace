// Package mserr defines the structured error model shared by every
// mediasync component.
//
// Every failure carries a stable machine readable code, the operation that
// failed and, whenever the input makes it possible, a source location: a
// logical track, a time in the canonical timebase, a byte offset or a source
// line number. Errors never silently repair input; the parsers aggregate them
// and the pipeline refuses to emit segments for a failed run.
package mserr

import (
	"fmt"
	"sort"
	"strings"
)

// Code is a stable identifier for a failure class.
type Code string

const (
	// InvalidTime reports a malformed or out-of-range timestamp.
	InvalidTime Code = "invalid_time"
	// InvalidRange reports a start/end pair that is not a valid interval.
	InvalidRange Code = "invalid_range"
	// NegativeDuration reports an interval whose end precedes its start.
	NegativeDuration Code = "negative_duration"
	// Overlap reports two cues that overlap in time.
	Overlap Code = "overlap"
	// DropFrameSkip reports a drop-frame timecode that names a skipped label.
	DropFrameSkip Code = "drop_frame_skip"
	// UnsupportedRate reports a frame rate the parser does not support.
	UnsupportedRate Code = "unsupported_rate"
	// TruncatedInput reports a box or packet that claims more bytes than exist.
	TruncatedInput Code = "truncated_input"
	// InvalidBox reports a structurally invalid container.
	InvalidBox Code = "invalid_box"
	// InvalidSample reports an invalid sample entry or timeline.
	InvalidSample Code = "invalid_sample"
	// OutOfBounds reports a size, count or offset outside configured limits.
	OutOfBounds Code = "out_of_bounds"
	// NoCommonKeyframe reports renditions without a shared segment boundary.
	NoCommonKeyframe Code = "no_common_keyframe"
	// MissingCoverage reports a segment span that a track does not cover.
	MissingCoverage Code = "missing_coverage"
	// CacheCorrupt reports cache metadata or content that failed verification.
	CacheCorrupt Code = "cache_corrupt"
	// DigestMismatch reports content that does not match its recorded digest.
	DigestMismatch Code = "digest_mismatch"
	// CheckpointInvalid reports an unreadable or inconsistent checkpoint.
	CheckpointInvalid Code = "checkpoint_invalid"
	// DuplicateSegment reports an attempt to commit the same segment twice.
	DuplicateSegment Code = "duplicate_segment"
	// Unsupported reports an input feature that is recognized but unsupported.
	Unsupported Code = "unsupported"
	// Internal reports an invariant violation inside mediasync.
	Internal Code = "internal"
)

// Error is the structured error returned across package boundaries.
type Error struct {
	Code  Code
	Op    string
	Track string
	Msg   string

	Tick    int64
	HasTick bool

	Byte    int64
	HasByte bool

	Line    int
	HasLine bool

	RangeStart int64
	RangeEnd   int64
	HasRange   bool

	Cause error
}

// New builds an Error without a location. Callers attach locations with the
// With* helpers, which return copies so that a shared prototype is never
// mutated.
func New(code Code, op, format string, args ...interface{}) *Error {
	return &Error{Code: code, Op: op, Msg: fmt.Sprintf(format, args...)}
}

// WithTrack records the logical input track (for example "video:800k").
func (e *Error) WithTrack(track string) *Error {
	c := *e
	c.Track = track
	return &c
}

// WithTick records a time in canonical ticks.
func (e *Error) WithTick(tick int64) *Error {
	c := *e
	c.Tick, c.HasTick = tick, true
	return &c
}

// WithByte records a byte offset in the input.
func (e *Error) WithByte(off int64) *Error {
	c := *e
	c.Byte, c.HasByte = off, true
	return &c
}

// WithLine records a one-based source line.
func (e *Error) WithLine(line int) *Error {
	c := *e
	c.Line, c.HasLine = line, true
	return &c
}

// WithRange records an inclusive-exclusive time range in canonical ticks.
func (e *Error) WithRange(start, end int64) *Error {
	c := *e
	c.RangeStart, c.RangeEnd, c.HasRange = start, end, true
	return &c
}

// WithCause attaches an underlying error while keeping the structured code.
func (e *Error) WithCause(err error) *Error {
	c := *e
	c.Cause = err
	return &c
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("mserr[")
	b.WriteString(string(e.Code))
	b.WriteString("]")
	if e.Op != "" {
		b.WriteString(" ")
		b.WriteString(e.Op)
	}
	if e.Track != "" {
		b.WriteString(" track=")
		b.WriteString(e.Track)
	}
	if e.HasLine {
		fmt.Fprintf(&b, " line=%d", e.Line)
	}
	if e.HasTick {
		fmt.Fprintf(&b, " tick=%d", e.Tick)
	}
	if e.HasRange {
		fmt.Fprintf(&b, " range=[%d,%d)", e.RangeStart, e.RangeEnd)
	}
	if e.HasByte {
		fmt.Fprintf(&b, " byte=%d", e.Byte)
	}
	if e.Msg != "" {
		b.WriteString(": ")
		b.WriteString(e.Msg)
	}
	if e.Cause != nil {
		b.WriteString(": ")
		b.WriteString(e.Cause.Error())
	}
	return b.String()
}

// Unwrap exposes the cause to errors.Is/errors.As.
func (e *Error) Unwrap() error { return e.Cause }

// Is lets errors.Is compare structured errors by code when both sides are
// *Error values.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t != nil && t.Code == e.Code
}

// List aggregates multiple structured errors. The parsers collect every
// problem in an input rather than stopping at the first one.
type List struct {
	Items []*Error
}

// Add appends err if it is non-nil. Nested lists are flattened. Plain errors
// are wrapped as Code Internal.
func (l *List) Add(err error) {
	if err == nil {
		return
	}
	switch v := err.(type) {
	case *List:
		if v == nil {
			return
		}
		l.Items = append(l.Items, v.Items...)
	case *Error:
		if v != nil {
			l.Items = append(l.Items, v)
		}
	default:
		l.Items = append(l.Items, New(Internal, "aggregate", "%v", err))
	}
}

// AddAll appends every non-nil error.
func (l *List) AddAll(errs ...error) {
	for _, err := range errs {
		l.Add(err)
	}
}

// Len returns the number of collected errors.
func (l *List) Len() int {
	if l == nil {
		return 0
	}
	return len(l.Items)
}

// Err returns nil for an empty list, otherwise the list itself.
func (l *List) Err() error {
	if l.Len() == 0 {
		return nil
	}
	return l
}

// Error renders every item on its own line.
func (l *List) Error() string {
	if l.Len() == 0 {
		return ""
	}
	parts := make([]string, 0, len(l.Items))
	for _, it := range l.Items {
		parts = append(parts, it.Error())
	}
	return strings.Join(parts, "\n")
}

// Unwrap exposes the items so errors.As/Is traverse them.
func (l *List) Unwrap() []error {
	if l == nil {
		return nil
	}
	out := make([]error, 0, len(l.Items))
	for _, it := range l.Items {
		out = append(out, it)
	}
	return out
}

// Sorted returns a deterministic copy ordered by location and code.
func (l *List) Sorted() []*Error {
	if l == nil {
		return nil
	}
	out := append([]*Error(nil), l.Items...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Track != b.Track {
			return a.Track < b.Track
		}
		if a.HasLine != b.HasLine {
			return a.HasLine
		}
		if a.HasLine && a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.HasTick != b.HasTick {
			return a.HasTick
		}
		if a.HasTick && a.Tick != b.Tick {
			return a.Tick < b.Tick
		}
		if a.HasByte != b.HasByte {
			return a.HasByte
		}
		if a.HasByte && a.Byte != b.Byte {
			return a.Byte < b.Byte
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		return a.Msg < b.Msg
	})
	return out
}

// Codes returns the sorted unique codes present in the list.
func (l *List) Codes() []Code {
	if l == nil || len(l.Items) == 0 {
		return nil
	}
	seen := make(map[Code]struct{}, len(l.Items))
	for _, it := range l.Items {
		seen[it.Code] = struct{}{}
	}
	out := make([]Code, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// From returns the first *Error found while unwrapping err. A *List yields
// its first item. It reports false when no structured error exists.
func From(err error) (*Error, bool) {
	for err != nil {
		switch e := err.(type) {
		case *Error:
			return e, true
		case *List:
			if e == nil || len(e.Items) == 0 {
				return nil, false
			}
			return e.Items[0], true
		case interface{ Unwrap() []error }:
			inner := e.Unwrap()
			if len(inner) == 0 {
				return nil, false
			}
			err = inner[0]
		case interface{ Unwrap() error }:
			err = e.Unwrap()
		default:
			return nil, false
		}
	}
	return nil, false
}

// HasCode reports whether err, or anything it wraps, carries code.
func HasCode(err error, code Code) bool {
	if err == nil {
		return false
	}
	switch v := err.(type) {
	case *Error:
		return v != nil && v.Code == code
	case *List:
		for _, it := range v.Items {
			if it.Code == code {
				return true
			}
		}
		return false
	case interface{ Unwrap() []error }:
		for _, inner := range v.Unwrap() {
			if HasCode(inner, code) {
				return true
			}
		}
		return false
	case interface{ Unwrap() error }:
		return HasCode(v.Unwrap(), code)
	}
	return false
}
