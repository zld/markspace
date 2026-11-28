// Package report defines the failure model shared by every mediacross
// subsystem and the stable, machine-readable case summaries produced by the
// acceptance entry point.
//
// Faults are deliberately expressed as logical coordinates (source id, track
// id, sample index, byte offset) rather than filesystem paths, so that failure
// reports and digests stay reproducible across runs and machines.
package report

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Stage names the subsystem in which a fault was detected. The value is part
// of the stable report format.
type Stage string

const (
	StageManifest Stage = "manifest"
	StageDemux    Stage = "demux"
	StageClock    Stage = "clock"
	StageMapping  Stage = "mapping"
	StageMux      Stage = "mux"
	StageVerify   Stage = "verify"
	StageTask     Stage = "task"
	StageInternal Stage = "internal"
)

// Class is a small, closed taxonomy of failures. Consumers may branch on it.
type Class string

const (
	ClassManifestInvalid   Class = "manifest_invalid"
	ClassInputMissing      Class = "input_missing"
	ClassUnsupportedFormat Class = "unsupported_format"
	ClassUnsupportedCodec  Class = "unsupported_codec"
	ClassUndeclaredCodec   Class = "undeclared_codec"
	ClassTruncated         Class = "truncated_input"
	ClassCorruptPacket     Class = "corrupt_packet"
	ClassUnknownTrack      Class = "unknown_track"
	ClassMissingTrack      Class = "missing_track"
	ClassInvalidTimestamp  Class = "invalid_timestamp"
	ClassTimebaseAmbiguity Class = "timebase_ambiguity"
	ClassWrapAmbiguity     Class = "wrap_ambiguity"
	ClassJumpAmbiguity     Class = "jump_ambiguity"
	ClassSampleTooLarge    Class = "sample_too_large"
	ClassSampleTable       Class = "sample_table_invalid"
	ClassOutputMismatch    Class = "output_mismatch"
	ClassVerifyFailed      Class = "verify_failed"
	ClassDependencyBlocked Class = "dependency_blocked"
	ClassIO                Class = "io_error"
	ClassInternal          Class = "internal_error"
)

// Offset denotes a byte offset inside a logical input stream. Type is one of
// "input" or "output" so a report never has to guess which side it refers to.
type Offset struct {
	Type  string
	Value int64
}

// Error is the structured fault used throughout mediacross. It implements
// error and supports errors.Is/errors.As through Unwrap.
type Error struct {
	Stage    Stage
	Class    Class
	Source   string
	Track    uint32
	Sample   int64 // 0-based sample index; -1 when not sample specific
	Offset   Offset
	Message  string
	Detail   string
	Original error
}

// New builds a fault with sample = -1 (not sample specific).
func New(stage Stage, class Class, format string, args ...any) *Error {
	return &Error{Stage: stage, Class: class, Sample: -1, Message: fmt.Sprintf(format, args...)}
}

// Error implements the error interface. The rendering is stable: no paths, no
// timestamps, no runtime data.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("[")
	b.WriteString(string(e.Stage))
	b.WriteString("/")
	b.WriteString(string(e.Class))
	b.WriteString("]")
	if e.Source != "" {
		b.WriteString(" source=")
		b.WriteString(e.Source)
	}
	if e.Track != 0 {
		fmt.Fprintf(&b, " track=%d", e.Track)
	}
	if e.Sample >= 0 {
		fmt.Fprintf(&b, " sample=%d", e.Sample)
	}
	if e.Offset.Type != "" {
		fmt.Fprintf(&b, " %s_offset=%d", e.Offset.Type, e.Offset.Value)
	}
	if e.Message != "" {
		b.WriteString(": ")
		b.WriteString(e.Message)
	}
	if e.Detail != "" {
		b.WriteString(" (")
		b.WriteString(e.Detail)
		b.WriteString(")")
	}
	return b.String()
}

// Unwrap exposes the underlying cause to errors.Is/errors.As.
func (e *Error) Unwrap() error { return e.Original }

// WithSource returns a copy annotated with a source id.
func (e *Error) WithSource(source string) *Error {
	c := *e
	c.Source = source
	return &c
}

// WithTrack returns a copy annotated with a track id.
func (e *Error) WithTrack(track uint32) *Error {
	c := *e
	c.Track = track
	return &c
}

// WithSample returns a copy annotated with a 0-based sample index.
func (e *Error) WithSample(sample int64) *Error {
	c := *e
	c.Sample = sample
	return &c
}

// WithInputOffset returns a copy annotated with an input byte offset.
func (e *Error) WithInputOffset(off int64) *Error {
	c := *e
	c.Offset = Offset{Type: "input", Value: off}
	return &c
}

// WithOutputOffset returns a copy annotated with an output byte offset.
func (e *Error) WithOutputOffset(off int64) *Error {
	c := *e
	c.Offset = Offset{Type: "output", Value: off}
	return &c
}

// WithDetail returns a copy annotated with free-form diagnostic detail.
func (e *Error) WithDetail(format string, args ...any) *Error {
	c := *e
	c.Detail = fmt.Sprintf(format, args...)
	return &c
}

// Wrap returns a copy of e carrying cause as the underlying error.
func (e *Error) Wrap(cause error) *Error {
	c := *e
	c.Original = cause
	return &c
}

// AsFault extracts a *Error from err, returning nil if err is not one.
func AsFault(err error) *Error {
	var f *Error
	if errors.As(err, &f) {
		return f
	}
	return nil
}

// WrapFault annotates err if it is already a *Error; otherwise it builds a new
// fault of the given stage and class that preserves the message text.
func WrapFault(stage Stage, class Class, err error) *Error {
	if err == nil {
		return nil
	}
	if f := AsFault(err); f != nil {
		return f
	}
	return New(stage, class, "%s", err.Error()).Wrap(err)
}

// Multi aggregates faults detected in one pass (for example a damaged input
// that yields several independently locatable problems). The first fault in
// insertion order is the primary one and is exposed via Error().
type Multi struct {
	Faults []*Error
}

// Add appends a fault.
func (m *Multi) Add(err error) {
	if err == nil {
		return
	}
	f := AsFault(err)
	if f == nil {
		f = New(StageInternal, ClassInternal, "%s", err.Error()).Wrap(err)
	}
	m.Faults = append(m.Faults, f)
}

// Empty reports whether no faults have been collected.
func (m *Multi) Empty() bool { return m == nil || len(m.Faults) == 0 }

// Err returns nil when no faults were collected, otherwise m itself.
func (m *Multi) Err() error {
	if m.Empty() {
		return nil
	}
	return m
}

// Error implements error, reporting the primary (first) fault and the total
// count.
func (m *Multi) Error() string {
	if m.Empty() {
		return "no faults"
	}
	if len(m.Faults) == 1 {
		return m.Faults[0].Error()
	}
	return fmt.Sprintf("%s (and %d more faults)", m.Faults[0].Error(), len(m.Faults)-1)
}

// Unwrap exposes the primary fault.
func (m *Multi) Unwrap() error {
	if m.Empty() {
		return nil
	}
	return m.Faults[0]
}

// Sorted returns a copy of the faults in deterministic report order.
func (m *Multi) Sorted() []*Error {
	out := append([]*Error(nil), m.Faults...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if a.Track != b.Track {
			return a.Track < b.Track
		}
		if a.Sample != b.Sample {
			return a.Sample < b.Sample
		}
		if a.Offset.Type != b.Offset.Type {
			return a.Offset.Type < b.Offset.Type
		}
		if a.Offset.Value != b.Offset.Value {
			return a.Offset.Value < b.Offset.Value
		}
		if a.Class != b.Class {
			return a.Class < b.Class
		}
		return a.Message < b.Message
	})
	return out
}
