// Package fault defines the locatable error model shared by every mediasync
// subsystem. A fault always names the stage that detected it; whenever the
// defect can be tied to media it also carries either a byte range (raw
// bitstream damage) or a time range on a named track (timeline damage).
package fault

import (
	"fmt"
	"sort"
)

// Severity distinguishes defects that make an asset untrustworthy from
// advisory findings that still allow processing.
type Severity uint8

const (
	// SevError marks a defect that must be reported and makes the run exit
	// with the "asset errors" status.
	SevError Severity = iota + 1
	// SevWarning marks an advisory finding.
	SevWarning
)

func (s Severity) String() string {
	if s == SevWarning {
		return "warning"
	}
	return "error"
}

// Kind enumerates the defect classes produced by the subsystems. Kinds are
// stable strings because they appear in logs and in the machine-readable
// report.
type Kind string

const (
	// Bitstream defects.
	KindTruncatedSegment Kind = "truncated-segment"
	KindIncompleteHeader Kind = "incomplete-header"
	KindIllegalLength    Kind = "illegal-length"
	KindForbiddenBit     Kind = "forbidden-bit"
	KindUnsupportedCodec Kind = "unsupported-codec"

	// Keyframe index defects.
	KindIndexOutOfRange Kind = "index-out-of-range"
	KindIndexDuplicate  Kind = "index-duplicate"
	KindIndexMislabeled Kind = "index-mislabeled"
	KindIndexInterval   Kind = "index-interval-deviation"
	KindIndexUnreadable Kind = "index-unreadable"

	// Timeline and alignment defects.
	KindMissingAnchor    Kind = "missing-anchor"
	KindNegativeDuration Kind = "negative-duration"
	KindAlignment        Kind = "alignment-exceeds-tolerance"
	KindWrap             Kind = "timestamp-wrap"
	KindDuplicateTS      Kind = "timestamp-duplicate"
	KindRegression       Kind = "timestamp-regression"
	KindOverflow         Kind = "timestamp-overflow"
	KindInvalidTimebase  Kind = "invalid-timebase"

	// Persistence defects.
	KindArtifactMismatch Kind = "artifact-mismatch"
	KindJournalCorrupt   Kind = "journal-corrupt"
	KindPublishConflict  Kind = "publish-conflict"
	KindStageStopped     Kind = "stage-stopped"
)

// ByteRange is a half-open byte interval [Start, End) in the source asset.
type ByteRange struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

// Valid reports whether the range is well formed.
func (r ByteRange) Valid() bool { return r.Start >= 0 && r.End >= r.Start }

// Len returns the number of bytes in the range.
func (r ByteRange) Len() int64 { return r.End - r.Start }

func (r ByteRange) String() string { return fmt.Sprintf("[%d,%d)", r.Start, r.End) }

// TickRange is a half-open time interval [Start, End) in ticks of Base.
type TickRange struct {
	Start int64  `json:"start"`
	End   int64  `json:"end"`
	Base  string `json:"base"`
}

// Valid reports whether the range is well formed and non-negative.
func (r TickRange) Valid() bool { return r.Start >= 0 && r.End >= r.Start }

// Len returns the number of ticks in the range.
func (r TickRange) Len() int64 { return r.End - r.Start }

func (r TickRange) String() string {
	return fmt.Sprintf("[%d,%d)@%s", r.Start, r.End, r.Base)
}

// Fault is one locatable defect.
type Fault struct {
	Stage    string     `json:"stage"`
	Kind     Kind       `json:"kind"`
	Severity Severity   `json:"severity"`
	TrackID  uint32     `json:"track_id,omitempty"`
	HasTrack bool       `json:"has_track,omitempty"`
	Bytes    *ByteRange `json:"bytes,omitempty"`
	Ticks    *TickRange `json:"ticks,omitempty"`
	Detail   string     `json:"detail"`
}

// String renders a fault in a single stable line usable in terminal output
// and journals.
func (f Fault) String() string {
	s := fmt.Sprintf("%s %s: %s", f.Stage, f.Severity, f.Kind)
	if f.HasTrack {
		s += fmt.Sprintf(" track=%d", f.TrackID)
	}
	if f.Bytes != nil {
		s += fmt.Sprintf(" bytes=%s", f.Bytes)
	}
	if f.Ticks != nil {
		s += fmt.Sprintf(" ticks=%s", f.Ticks)
	}
	if f.Detail != "" {
		s += " (" + f.Detail + ")"
	}
	return s
}

// Report is the set of faults gathered for one stage or one run.
type Report struct {
	Stage  string  `json:"stage"`
	Faults []Fault `json:"faults"`
}

// Add appends a fault.
func (r *Report) Add(f Fault) {
	if f.Stage == "" {
		f.Stage = r.Stage
	}
	if f.Severity == 0 {
		f.Severity = SevError
	}
	r.Faults = append(r.Faults, f)
}

// Errors counts error-severity faults.
func (r Report) Errors() int { return countSeverity(r.Faults, SevError) }

// Warnings counts warning-severity faults.
func (r Report) Warnings() int { return countSeverity(r.Faults, SevWarning) }

// HasErrors reports whether any fault has error severity.
func (r Report) HasErrors() bool { return r.Errors() > 0 }

// Sorted returns a deterministic ordering: stage, track, kind, then the
// earliest byte and tick offsets.
func (r Report) Sorted() []Fault {
	out := append([]Fault(nil), r.Faults...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Stage != b.Stage {
			return a.Stage < b.Stage
		}
		if a.TrackID != b.TrackID || a.HasTrack != b.HasTrack {
			return a.TrackID < b.TrackID
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if ab, bb := byteStart(a.Bytes), byteStart(b.Bytes); ab != bb {
			return ab < bb
		}
		if at, bt := tickStart(a.Ticks), tickStart(b.Ticks); at != bt {
			return at < bt
		}
		return a.Detail < b.Detail
	})
	return out
}

func countSeverity(fs []Fault, sev Severity) int {
	n := 0
	for _, f := range fs {
		if f.Severity == sev {
			n++
		}
	}
	return n
}

func byteStart(r *ByteRange) int64 {
	if r == nil {
		return -1
	}
	return r.Start
}

func tickStart(r *TickRange) int64 {
	if r == nil {
		return -1
	}
	return r.Start
}

// Collector accumulates faults while a stage runs.
type Collector struct {
	stage  string
	faults []Fault
}

// NewCollector returns a collector that stamps faults with stage.
func NewCollector(stage string) *Collector { return &Collector{stage: stage} }

// Add appends f, filling in the stage when it is empty.
func (c *Collector) Add(f Fault) {
	if f.Stage == "" {
		f.Stage = c.stage
	}
	if f.Severity == 0 {
		f.Severity = SevError
	}
	c.faults = append(c.faults, f)
}

// Errorf appends an error-severity fault.
func (c *Collector) Errorf(kind Kind, format string, args ...any) {
	c.Add(Fault{Kind: kind, Severity: SevError, Detail: fmt.Sprintf(format, args...)})
}

// Faults returns a copy of the collected faults.
func (c *Collector) Faults() []Fault { return append([]Fault(nil), c.faults...) }

// Report returns the collector contents as a Report.
func (c *Collector) Report() Report { return Report{Stage: c.stage, Faults: c.Faults()} }

// Errors counts error-severity faults collected so far.
func (c *Collector) Errors() int { return countSeverity(c.faults, SevError) }
