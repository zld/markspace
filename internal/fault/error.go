// Package fault defines the offset-preserving error model shared by the
// manifest, probe, index and pipeline subsystems. Every error that can be
// traced back to an input byte position carries the ORIGINAL offset inside
// the offending file, never a position after some internal conversion.
package fault

import (
	"errors"
	"fmt"
)

// Kind classifies an error by the subsystem rule that produced it.
type Kind string

const (
	KindInvalidPath  Kind = "invalid_path"
	KindMissing      Kind = "missing_asset"
	KindTruncated    Kind = "truncated_input"
	KindInvalidBox   Kind = "invalid_box"
	KindTooLarge     Kind = "asset_too_large"
	KindTooDeep      Kind = "structure_too_deep"
	KindTimeOverflow Kind = "time_overflow"
	KindManifest     Kind = "manifest"
	KindDigest       Kind = "digest"
	KindCheckpoint   Kind = "checkpoint"
)

// Error preserves the file and the original byte offset that an input
// failure was detected at. Offset is measured inside File from byte zero.
type Error struct {
	Kind   Kind
	File   string
	Offset int64
	Line   int
	Op     string
	Err    error
}

func (e *Error) Error() string {
	loc := e.File
	if e.Line > 0 {
		loc = fmt.Sprintf("%s:%d", loc, e.Line)
	}
	if e.Offset >= 0 {
		loc = fmt.Sprintf("%s@offset %d", loc, e.Offset)
	}
	if e.Op != "" {
		return fmt.Sprintf("%s: %s: %v", e.Op, loc, e.Err)
	}
	return fmt.Sprintf("%s: %v", loc, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

// New builds an offset-aware error. A negative offset means "not byte
// addressable" (for example a manifest semantic error) and is omitted.
func New(kind Kind, file string, offset int64, op string, err error) *Error {
	return &Error{Kind: kind, File: file, Offset: offset, Op: op, Err: err}
}

// AtLine attaches a 1-based manifest line number to an existing error.
func AtLine(err *Error, line int) *Error {
	cp := *err
	cp.Line = line
	return &cp
}

// FirstOffset returns the smallest non-negative original offset found in
// errs, or -1 when none of the errors is byte addressable.
func FirstOffset(errs []error) int64 {
	first := int64(-1)
	for _, err := range errs {
		var fe *Error
		if errors.As(err, &fe) && fe.Offset >= 0 {
			if first < 0 || fe.Offset < first {
				first = fe.Offset
			}
		}
	}
	return first
}

// Has reports whether any error in errs matches kind.
func Has(errs []error, kind Kind) bool {
	for _, err := range errs {
		var fe *Error
		if errors.As(err, &fe) && fe.Kind == kind {
			return true
		}
	}
	return false
}
