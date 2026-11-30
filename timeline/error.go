package timeline

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Severity separates defects that must block a manifest from observations
// that are recorded but tolerated.
type Severity int

const (
	// SeverityWarning records a tolerated anomaly.
	SeverityWarning Severity = iota + 1
	// SeverityFatal records an input defect that forbids publication.
	SeverityFatal
)

func (s Severity) String() string {
	if s == SeverityFatal {
		return "fatal"
	}
	return "warning"
}

// MarshalJSON renders the severity as a string.
func (s Severity) MarshalJSON() ([]byte, error) {
	return []byte(`"` + s.String() + `"`), nil
}

// SourceLoc pins a defect to an input file, an optional track and a byte
// offset. Track is empty for container-level defects.
type SourceLoc struct {
	Path   string `json:"path"`
	Track  string `json:"track,omitempty"`
	Offset int64  `json:"offset"`
}

// String renders "path@offset [track]".
func (l SourceLoc) String() string {
	s := fmt.Sprintf("%s@%d", l.Path, l.Offset)
	if l.Track != "" {
		s += " [" + l.Track + "]"
	}
	return s
}

// IsZero reports whether the location names no file.
func (l SourceLoc) IsZero() bool { return l.Path == "" }

// Issue is a structured defect record. It is emitted into the manifest and
// into terminal reports verbatim.
type Issue struct {
	Code     string    `json:"code"`
	Severity Severity  `json:"severity"`
	Loc      SourceLoc `json:"loc"`
	Detail   string    `json:"detail"`
}

// Error implements error.
func (i Issue) Error() string {
	return fmt.Sprintf("%s: %s: %s (%s)", i.Severity, i.Code, i.Detail, i.Loc)
}

// Unwrap lets errors.Is match by code through a typed wrapper.
func (i Issue) Unwrap() error { return codeError(i.Code) }

type codeError string

func (c codeError) Error() string { return string(c) }

// NewIssue builds a defect record.
func NewIssue(code string, sev Severity, loc SourceLoc, format string, args ...any) Issue {
	return Issue{Code: code, Severity: sev, Loc: loc, Detail: fmt.Sprintf(format, args...)}
}

// WithTrack returns a copy carrying the given track identifier.
func (i Issue) WithTrack(track string) Issue {
	i.Loc.Track = track
	return i
}

// Issues is an ordered defect collection.
type Issues []Issue

// Add appends issues.
func (is *Issues) Add(more ...Issue) { *is = append(*is, more...) }

// Has reports whether an issue with the given code exists.
func (is Issues) Has(code string) bool {
	for _, i := range is {
		if i.Code == code {
			return true
		}
	}
	return false
}

// Fatal reports whether any issue forbids publication.
func (is Issues) Fatal() bool {
	for _, i := range is {
		if i.Severity == SeverityFatal {
			return true
		}
	}
	return false
}

// Err collapses the fatal issues into one error, ordered by path then offset,
// so that diagnostics are reproducible. It returns nil when nothing is fatal.
func (is Issues) Err() error {
	if !is.Fatal() {
		return nil
	}
	fatal := make([]Issue, 0, len(is))
	for _, i := range is {
		if i.Severity == SeverityFatal {
			fatal = append(fatal, i)
		}
	}
	sort.SliceStable(fatal, func(a, b int) bool {
		if fatal[a].Loc.Path != fatal[b].Loc.Path {
			return fatal[a].Loc.Path < fatal[b].Loc.Path
		}
		if fatal[a].Loc.Offset != fatal[b].Loc.Offset {
			return fatal[a].Loc.Offset < fatal[b].Loc.Offset
		}
		return fatal[a].Code < fatal[b].Code
	})
	msgs := make([]string, len(fatal))
	for n, i := range fatal {
		msgs[n] = i.Error()
	}
	return errors.New(strings.Join(msgs, "\n"))
}

// Sorted returns the issues ordered by file, offset, track and code.
func (is Issues) Sorted() Issues {
	out := append(Issues(nil), is...)
	sort.SliceStable(out, func(a, b int) bool {
		if out[a].Loc.Path != out[b].Loc.Path {
			return out[a].Loc.Path < out[b].Loc.Path
		}
		if out[a].Loc.Offset != out[b].Loc.Offset {
			return out[a].Loc.Offset < out[b].Loc.Offset
		}
		if out[a].Loc.Track != out[b].Loc.Track {
			return out[a].Loc.Track < out[b].Loc.Track
		}
		return out[a].Code < out[b].Code
	})
	return out
}

// Well-known issue codes. They are part of the manifest schema.
const (
	CodeTruncatedBox   = "mp4.truncated_box"
	CodeInvalidLength  = "mp4.invalid_length"
	CodeUnsupportedBox = "mp4.unsupported_box"
	CodeBadTimestamp   = "ts.ambiguous_wrap"
	CodeTimebaseChange = "ts.timebase_change"
	CodeMetadataDup    = "meta.duplicate"
	CodeMetadataLate   = "meta.late"
	CodeMetadataBad    = "meta.invalid_payload"
	CodeManifestAbsent = "segment.boundary_missing"
	CodeRTPLossWindow  = "rtp.loss_out_of_window"
	CodeRTPSequence    = "rtp.sequence_error"
	CodeFingerprint    = "input.fingerprint_changed"
	CodeCheckpoint     = "checkpoint.input_changed"
	CodeInternal       = "internal.error"
)
