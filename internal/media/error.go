package media

import (
	"errors"
	"fmt"
)

// Location points at the source of an error: a manifest position, a file
// byte offset, or a segment ordinal. Fields that do not apply stay zero and
// are omitted from the rendered message.
type Location struct {
	Path       string `json:"path,omitempty"`
	Line       int    `json:"line,omitempty"`
	ByteOffset int64  `json:"byte_offset,omitempty"`
	SegmentSeq int    `json:"segment_seq,omitempty"`
}

// String renders the location in a stable, grep-friendly format.
func (l Location) String() string {
	s := l.Path
	if s == "" {
		s = "<input>"
	}
	switch {
	case l.Line > 0:
		return fmt.Sprintf("%s:%d", s, l.Line)
	case l.ByteOffset > 0:
		return fmt.Sprintf("%s@offset %d", s, l.ByteOffset)
	case l.SegmentSeq > 0:
		return fmt.Sprintf("%s#segment %d", s, l.SegmentSeq)
	default:
		return s
	}
}

// LocatableError wraps a sentinel cause with a source location and a
// human readable detail. It always carries a location so damaged input is
// never reported without a path, offset or segment ordinal.
type LocatableError struct {
	Loc Location `json:"location"`
	Op  string   `json:"op"`
	Err error    `json:"-"`
	Msg string   `json:"message"`
}

// Error implements the error interface.
func (e *LocatableError) Error() string {
	base := e.Msg
	if e.Err != nil {
		if base != "" {
			base += ": "
		}
		base += e.Err.Error()
	}
	if e.Op != "" {
		return fmt.Sprintf("%s at %s: %s", e.Op, e.Loc.String(), base)
	}
	return fmt.Sprintf("%s: %s", e.Loc.String(), base)
}

// Unwrap enables errors.Is/As against the wrapped sentinel.
func (e *LocatableError) Unwrap() error { return e.Err }

// Locate builds a LocatableError. err is normally one of the package
// sentinels; detail may be empty.
func Locate(op string, loc Location, err error, detail string) *LocatableError {
	return &LocatableError{Op: op, Loc: loc, Err: err, Msg: detail}
}

// AsLocatable extracts a *LocatableError from an error chain.
func AsLocatable(err error) (*LocatableError, bool) {
	var le *LocatableError
	if errors.As(err, &le) {
		return le, true
	}
	return nil, false
}
