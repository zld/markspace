// Package model defines the cross-module error model shared by the
// ingest, timeline, render, fanout, recovery and manifest subsystems.
package model

import (
	"errors"
	"fmt"
)

// Code classifies errors across modules.
type Code string

const (
	CodeTruncated   Code = "truncated"    // input ends before a declared structure
	CodeOutOfRange  Code = "out_of_range" // declared length exceeds enclosing bounds
	CodeUnsupported Code = "unsupported"  // valid input, unsupported feature
	CodeConflict    Code = "conflict"     // contradictory metadata sources
	CodeState       Code = "state"        // illegal stage transition
	CodeCorrupt     Code = "corrupt"      // input failed integrity checks
	CodeVerify      Code = "verify"       // artifact does not match manifest
	CodeIO          Code = "io"           // filesystem failure
)

// Error carries a machine-readable code, a dotted field path and, for
// input-format errors, the file offset at which the problem was found.
type Error struct {
	Code   Code   `json:"code"`
	Path   string `json:"path"`
	Offset int64  `json:"offset"` // -1 when not tied to a file position
	Msg    string `json:"msg"`
}

// New builds an *Error. Pass offset -1 when not applicable.
func New(code Code, path string, offset int64, format string, args ...any) *Error {
	return &Error{Code: code, Path: path, Offset: offset, Msg: fmt.Sprintf(format, args...)}
}

func (e *Error) Error() string {
	if e.Offset >= 0 {
		return fmt.Sprintf("%s: %s (offset=%d path=%s)", e.Code, e.Msg, e.Offset, e.Path)
	}
	return fmt.Sprintf("%s: %s (path=%s)", e.Code, e.Msg, e.Path)
}

// IsCode reports whether err (or anything it wraps) is a *Error with code c.
func IsCode(err error, c Code) bool {
	var me *Error
	if errors.As(err, &me) {
		return me.Code == c
	}
	return false
}

// CodeOf extracts the code of err, defaulting to CodeIO for foreign errors.
func CodeOf(err error) Code {
	var me *Error
	if errors.As(err, &me) {
		return me.Code
	}
	return CodeIO
}
