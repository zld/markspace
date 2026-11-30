package pipeline

import (
	"fmt"
	"sort"

	"mediad/media"
	"mediad/timeline"
)

// SyncReport summarises cross-representation timing.
type SyncReport struct {
	// MaxABSDiffMS is the largest difference between any representation's cut
	// and the reference cut for the same aligned row. This is the quantity
	// that matters for A/V and multi-bitrate sync: every rendition must
	// present the same programme instant at the same wall time.
	MaxABSDiffMS float64
	// Events counts the (row, representation) pairs compared.
	Events int
	// PerRep carries the worst difference observed for each representation.
	PerRep map[string]float64
}

// MeasureSync compares each aligned row's members against the row start, which
// is the reference representation's cut. A member whose cut differs by more
// than one frame is already a fatal alignment issue; this report quantifies
// the residual so the acceptance threshold is checkable.
//
// Distances are computed as exact rationals and converted to float
// milliseconds only for reporting.
func MeasureSync(rows []Segment, reps []media.Representation) SyncReport {
	rep := SyncReport{PerRep: map[string]float64{}}
	byName := map[string]media.Representation{}
	for _, r := range reps {
		byName[r.Name] = r
	}
	worst := map[string]timeline.Rational{}
	for _, row := range rows {
		for _, m := range row.Members {
			r, ok := byName[m.Representation]
			if !ok || r.Timescale == 0 {
				continue
			}
			memberSec, err := tickToSeconds(m.StartTicks, r.Timescale)
			if err != nil {
				continue
			}
			d, err := memberSec.Sub(row.Start)
			if err != nil {
				continue
			}
			d = d.Abs()
			rep.Events++
			if cur, ok := worst[m.Representation]; !ok || d.Cmp(cur) > 0 {
				worst[m.Representation] = d
			}
		}
	}
	for name, d := range worst {
		ms := d.Float() * 1000
		rep.PerRep[name] = ms
		if ms > rep.MaxABSDiffMS {
			rep.MaxABSDiffMS = ms
		}
	}
	return rep
}

// tickToSeconds converts whole ticks to an exact rational time.
func tickToSeconds(ticks uint64, timescale uint32) (timeline.Rational, error) {
	if ticks > 1<<53 {
		return timeline.Rational{}, fmt.Errorf("pipeline: tick %d too large", ticks)
	}
	return timeline.NewRational(int64(ticks), int64(timescale))
}

// SyncSummary renders the worst per-representation differences in a stable
// order, for terminal output.
func (r SyncReport) SyncSummary() []string {
	names := make([]string, 0, len(r.PerRep))
	for n := range r.PerRep {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, fmt.Sprintf("%s=%.3fms", n, r.PerRep[n]))
	}
	return out
}

// MetadataSummary describes extracted timed metadata for reporting.
type MetadataSummary struct {
	Emsgs    int
	Chapters int
	ID3      int
	SEI      int
}

// SummariseMetadata counts extracted metadata across representations.
func SummariseMetadata(prepared []representationInput) MetadataSummary {
	var s MetadataSummary
	for _, pi := range prepared {
		if pi.pres == nil {
			continue
		}
		s.Emsgs += len(pi.pres.Emsgs)
		s.Chapters += len(pi.pres.Chapters)
		s.ID3 += len(pi.pres.ID3)
		for _, ev := range pi.events {
			if ev.Kind == timeline.KindSEI {
				s.SEI++
			}
		}
	}
	return s
}

// EventCount returns the number of deduplicated events across inputs.
func EventCount(prepared []representationInput) int {
	n := 0
	for _, pi := range prepared {
		n += len(pi.events)
	}
	return n
}
