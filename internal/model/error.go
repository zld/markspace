package model

import (
	"errors"
	"fmt"
	"strings"
)

// IssueCode classifies a recoverable observation or a hard fault.
type IssueCode string

const (
	CodeTruncatedSample  IssueCode = "truncated_sample"
	CodeInvalidTimestamp IssueCode = "invalid_timestamp"
	CodeClockWrap        IssueCode = "clock_wrap"
	CodeSourceSwitch     IssueCode = "source_switch"
	CodeOffsetOutOfRange IssueCode = "offset_out_of_range"
	CodeDigestMismatch   IssueCode = "digest_mismatch"
	CodeIncompleteIndex  IssueCode = "incomplete_index"
	CodeInvalidTimescale IssueCode = "invalid_timescale"
	CodeIndexLimit       IssueCode = "index_limit"
	CodeInfeasible       IssueCode = "infeasible"
	CodeVerifyFailed     IssueCode = "verify_failed"
	CodeInterrupted      IssueCode = "interrupted"
)

// Issue is a structured, user-facing fault or repair observation. Every
// media-related issue names the track and byte offset when one is known.
type Issue struct {
	Code        IssueCode `json:"code"`
	Track       int       `json:"track,omitempty"`
	Offset      int64     `json:"offset"`
	RawNS       int64     `json:"raw_ns,omitempty"`
	Recoverable bool      `json:"recoverable"`
	StopTrack   bool      `json:"stop_track,omitempty"`
	Message     string    `json:"message"`
}

// Error formats the issue in the stable "code=... track=... offset=..."
// vocabulary printed by the CLI.
func (i Issue) Error() string {
	parts := []string{fmt.Sprintf("code=%s", i.Code)}
	if i.Track != 0 {
		parts = append(parts, fmt.Sprintf("track=%d", i.Track))
	}
	parts = append(parts, fmt.Sprintf("offset=%d", i.Offset))
	if i.RawNS != 0 {
		parts = append(parts, fmt.Sprintf("raw_ns=%d", i.RawNS))
	}
	parts = append(parts, fmt.Sprintf("recoverable=%t", i.Recoverable))
	if i.StopTrack {
		parts = append(parts, "stop_track=true")
	}
	parts = append(parts, fmt.Sprintf("message=%q", i.Message))
	return strings.Join(parts, " ")
}

// Error is the structured error returned by library operations. It keeps the
// primary code plus every issue discovered along the way.
type Error struct {
	Op     string
	Code   IssueCode
	Issues []Issue
	Err    error
}

// NewError builds an Error with a single primary code.
func NewError(op string, code IssueCode, format string, args ...interface{}) *Error {
	return &Error{Op: op, Code: code, Err: fmt.Errorf(format, args...)}
}

// WithIssue appends a structured issue and returns the receiver.
func (e *Error) WithIssue(issues ...Issue) *Error {
	e.Issues = append(e.Issues, issues...)
	return e
}

// Error implements error.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString(e.Op)
	if e.Code != "" {
		fmt.Fprintf(&b, ": %s", e.Code)
	}
	if e.Err != nil {
		fmt.Fprintf(&b, ": %v", e.Err)
	}
	for _, issue := range e.Issues {
		fmt.Fprintf(&b, "; %s", issue.Error())
	}
	return b.String()
}

// Unwrap exposes the wrapped cause to errors.Is/As.
func (e *Error) Unwrap() error { return e.Err }

// HasCode reports whether err (or a nested Error) carries code.
func HasCode(err error, code IssueCode) bool {
	var target *Error
	if errors.As(err, &target) && target.Code == code {
		return true
	}
	return false
}

// Exit codes are part of the public command contract.
const (
	ExitOK          = 0
	ExitInvalid     = 1
	ExitDamaged     = 2
	ExitInfeasible  = 1
	ExitInterrupted = 75
)

// ExitCode maps a library error onto the documented process exit status.
func ExitCode(err error) int {
	if err == nil {
		return ExitOK
	}
	var target *Error
	if !errors.As(err, &target) {
		return ExitInvalid
	}
	switch target.Code {
	case CodeInfeasible:
		return ExitInfeasible
	case CodeVerifyFailed, CodeDigestMismatch, CodeIncompleteIndex:
		if target.Code == CodeDigestMismatch || target.Code == CodeIncompleteIndex {
			return ExitDamaged
		}
		return ExitInvalid
	case CodeTruncatedSample, CodeInvalidTimestamp, CodeOffsetOutOfRange:
		return ExitDamaged
	case CodeInterrupted:
		return ExitInterrupted
	}
	for _, issue := range target.Issues {
		switch issue.Code {
		case CodeTruncatedSample, CodeInvalidTimestamp, CodeOffsetOutOfRange:
			return ExitDamaged
		}
	}
	return ExitInvalid
}
