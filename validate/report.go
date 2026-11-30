package validate

import (
	"bytes"
	"fmt"

	"streamcheck/timeline"
)

// GapSummary aggregates RTP gap records per track.
type GapSummary struct {
	Track    string
	GapCount int
	Missing  int
	FirstOff int64
}

// Report is the verification summary produced at the end of a run.
type Report struct {
	Errors            []*timeline.MediaError
	Gaps              []GapSummary
	RecoverableErrors int
	FatalErrors       int
	OutOfBoundsEvents int
	MaxAlignmentTicks int64
	Pass              bool
}

// Build assembles a report from the pipeline error bag, RTP gap records and
// the measured alignment error. Pass requires zero fatal errors and an
// alignment error no greater than one common-clock tick.
func Build(bag *timeline.ErrorBag, gapTracks map[string][]timeline.PacketGap,
	outOfBounds int, maxAlign int64) Report {
	r := Report{
		Errors:            append([]*timeline.MediaError(nil), bag.All()...),
		RecoverableErrors: bag.RecoverableCount(),
		FatalErrors:       bag.FatalCount(),
		OutOfBoundsEvents: outOfBounds,
		MaxAlignmentTicks: maxAlign,
	}
	for track, gaps := range gapTracks {
		if len(gaps) == 0 {
			continue
		}
		s := GapSummary{Track: track, GapCount: len(gaps), FirstOff: gaps[0].ByteOffset}
		for _, g := range gaps {
			s.Missing += g.Count
		}
		r.Gaps = append(r.Gaps, s)
	}
	r.Pass = r.FatalErrors == 0 && maxAlign <= 1
	return r
}

// Text renders a deterministic, script-friendly report. Errors are printed in
// arrival order so the original source-offset record is never overwritten by
// later recovery.
func (r Report) Text() string {
	var b bytes.Buffer
	fmt.Fprintf(&b, "pass=%t\n", r.Pass)
	fmt.Fprintf(&b, "recoverable_errors=%d\n", r.RecoverableErrors)
	fmt.Fprintf(&b, "fatal_errors=%d\n", r.FatalErrors)
	fmt.Fprintf(&b, "out_of_bounds_events=%d\n", r.OutOfBoundsEvents)
	fmt.Fprintf(&b, "max_alignment_error_ticks=%d\n", r.MaxAlignmentTicks)
	for _, g := range r.Gaps {
		fmt.Fprintf(&b, "gap track=%s gap_count=%d missing_packets=%d first_offset=%d\n",
			g.Track, g.GapCount, g.Missing, g.FirstOff)
	}
	for _, e := range r.Errors {
		fmt.Fprintf(&b, "error stage=%s op=%s track=%s offset=%d recoverable=%t msg=%q\n",
			e.Stage, e.Op, e.Track, e.ByteOffset, e.Recoverable, e.Message)
	}
	return b.String()
}
