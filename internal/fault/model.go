// Package fault defines the anomaly vocabulary shared by every subsystem.
// Every detected condition becomes an Event with a left-closed, right-open
// interval over input packet ordinals, a stable error code, a severity and a
// recovery state. Nothing in this package knows how a fault is detected;
// detectors only classify.
package fault

import "fmt"

// Code is a stable, machine-readable anomaly identifier. Codes are part of
// the on-disk checkpoint and evidence formats and must not be renamed.
type Code string

const (
	// RTP layer.
	CodeRTPDuplicate  Code = "rtp/duplicate"
	CodeRTPReordered  Code = "rtp/reordered"
	CodeRTPGap        Code = "rtp/gap"
	CodeRTPLate       Code = "rtp/late-outside-window"
	CodeRTPBadPacket  Code = "rtp/malformed-packet"
	CodeRTPSeqRestart Code = "rtp/sequence-restart"

	// TS layer.
	CodeTSSyncLost     Code = "ts/sync-lost"
	CodeTSTruncated    Code = "ts/truncated-packet"
	CodeTSBadPID       Code = "ts/pid-undeterminable"
	CodeTSUnknownBound Code = "ts/boundary-undeterminable"

	// Continuity counter layer.
	CodeCCDuplicate     Code = "cc/duplicate"
	CodeCCJump          Code = "cc/jump"
	CodeCCGap           Code = "cc/gap"
	CodeCCDiscontinuity Code = "cc/discontinuity-indicator"

	// PSI layer.
	CodePSICRC         Code = "psi/crc-mismatch"
	CodePSIVersion     Code = "psi/version-change"
	CodePSIMissing     Code = "psi/missing-section"
	CodePSISectionLost Code = "psi/section-lost"

	// PCR layer.
	CodePCRWrap       Code = "pcr/wrap"
	CodePCRRegressive Code = "pcr/regression"
	CodePCROverflow   Code = "pcr/overflow"
	CodePCRMissing    Code = "pcr/missing"

	// Rendering and index layer.
	CodeDurationMismatch  Code = "render/duration-mismatch"
	CodeTimingBias        Code = "render/timing-bias"
	CodeContentMismatch   Code = "render/content-mismatch"
	CodeTrackGap          Code = "render/track-gap"
	CodeCheckpointCorrupt Code = "index/checkpoint-corrupt"
	CodeIndexChecksum     Code = "index/checksum-mismatch"
)

// Severity ranks how strongly an event should influence the process exit
// status. It is deliberately coarse.
type Severity int

const (
	SevInfo Severity = iota
	SevWarning
	SevError
)

// String renders the severity for terminal output.
func (s Severity) String() string {
	switch s {
	case SevInfo:
		return "info"
	case SevWarning:
		return "warn"
	case SevError:
		return "error"
	default:
		return fmt.Sprintf("severity(%d)", int(s))
	}
}

// Recovery describes what the pipeline did after detecting the event.
type Recovery int

const (
	// RecoveredNone means nothing was repaired; the event is final.
	RecoveredNone Recovery = iota
	// RecoveredContinued means scanning continued past the defect with no
	// synthetic media inserted.
	RecoveredContinued
	// RecoveredResynced means the reader re-anchored on a later boundary.
	RecoveredResynced
	// RecoveredRecomputed means a cached result was recomputed from input.
	RecoveredRecomputed
	// RecoveredPending means recovery has not been attempted yet.
	RecoveredPending
)

// String renders the recovery state.
func (r Recovery) String() string {
	switch r {
	case RecoveredNone:
		return "none"
	case RecoveredContinued:
		return "continued"
	case RecoveredResynced:
		return "resynced"
	case RecoveredRecomputed:
		return "recomputed"
	case RecoveredPending:
		return "pending"
	default:
		return fmt.Sprintf("recovery(%d)", int(r))
	}
}

// Source names the subsystem that produced an event.
type Source string

const (
	SourceRTP      Source = "rtp"
	SourceTS       Source = "ts"
	SourcePSI      Source = "psi"
	SourcePCR      Source = "pcr"
	SourceCC       Source = "cc"
	SourceRender   Source = "render"
	SourceIndex    Source = "index"
	SourceEvidence Source = "evidence"
)

// Track identifies a rendition track such as "video" or "audio".
type Track string

// Interval is a left-closed, right-open range of input packet ordinals
// [Start, End). Ordinals are assigned in input arrival order by the fixture
// reader and never renumbered by reordering.
type Interval struct {
	Start uint64 `json:"start"`
	End   uint64 `json:"end"`
}

// Empty reports whether the interval contains nothing.
func (i Interval) Empty() bool { return i.End <= i.Start }

// Len returns the number of ordinal positions covered.
func (i Interval) Len() uint64 {
	if i.Empty() {
		return 0
	}
	return i.End - i.Start
}

// Contains reports whether ordinal x falls in the interval.
func (i Interval) Contains(x uint64) bool { return x >= i.Start && x < i.End }

// Overlaps reports whether two intervals share at least one ordinal.
func (i Interval) Overlaps(o Interval) bool {
	return i.Start < o.End && o.Start < i.End
}

// Valid checks ordering, including zero-length intervals that still mark a
// single boundary position.
func (i Interval) Valid() bool { return i.End >= i.Start }

// Event is one recorded anomaly. All fields are JSON-safe and stable so the
// anomaly list can be diffed between a resumed run and a full rerun.
type Event struct {
	Code     Code     `json:"code"`
	Source   Source   `json:"source"`
	Severity Severity `json:"severity"`
	Recovery Recovery `json:"recovery"`
	Track    Track    `json:"track,omitempty"`
	PID      int      `json:"pid"`
	// PIDKnown distinguishes PID 0 (valid PAT PID) from "no PID could be
	// determined", which is recorded with PIDKnown false.
	PIDKnown bool `json:"pid_known"`
	// PacketOffset is the byte offset of the offending packet in the input
	// stream, or -1 when the input is not byte-addressable at this layer.
	PacketOffset int64 `json:"packet_offset"`
	// Ordinal is the input arrival ordinal of the offending packet.
	Ordinal uint64 `json:"ordinal"`
	// Span is the input interval affected by the event.
	Span Interval `json:"span"`
	// TimeNS and TimeKnown carry the shared integer time base when the
	// detector could place the event on the media timeline.
	TimeNS    int64 `json:"time_ns"`
	TimeKnown bool  `json:"time_known"`
	// Detail is a short human-readable explanation. It must be
	// deterministic: the same input must produce the same string.
	Detail string `json:"detail"`
	// Extra holds detector-specific stable key/value facts.
	Extra map[string]string `json:"extra,omitempty"`
}

// Key returns a total ordering key so anomaly lists are compared as sets
// after sorting, never by insertion order.
func (e Event) Key() string {
	pid := "unknown"
	if e.PIDKnown {
		pid = fmt.Sprintf("%d", e.PID)
	}
	return fmt.Sprintf("%s|%s|%s|%d|%s|%d-%d|%s",
		e.Code, e.Source, e.Track, e.Ordinal, pid, e.Span.Start, e.Span.End, e.Detail)
}

// List is a sortable collection of events.
type List []Event

func (l List) Len() int      { return len(l) }
func (l List) Swap(i, j int) { l[i], l[j] = l[j], l[i] }
func (l List) Less(i, j int) bool {
	if l[i].Ordinal != l[j].Ordinal {
		return l[i].Ordinal < l[j].Ordinal
	}
	if l[i].Code != l[j].Code {
		return l[i].Code < l[j].Code
	}
	return l[i].Key() < l[j].Key()
}

// CountByCode returns the number of events per code.
func (l List) CountByCode() map[Code]int {
	out := make(map[Code]int, len(l))
	for _, e := range l {
		out[e.Code]++
	}
	return out
}

// HasFatal reports whether any event is severe enough that results after it
// cannot be trusted without recovery.
func (l List) HasFatal() bool {
	for _, e := range l {
		if e.Severity == SevError && e.Recovery == RecoveredPending {
			return true
		}
	}
	return false
}
