// Package range executes precise half-open [start,end) reads over a random
// access index and returns every intersecting sample with its source offset.
package rng

import (
	"sort"

	"mediakernel/internal/fault"
	"mediakernel/internal/index"
)

// Bounds is a half-open time window in a track's own tick timescale.
type Bounds struct {
	TrackID uint32
	Start   uint64
	End     uint64
}

// Matched is one sample intersecting the requested window.
type Matched struct {
	Entry      index.Entry
	SourceFrom uint64 // first byte to read inside the source file
	SourceTo   uint64 // exclusive end of the intersecting bytes
	TickFrom   uint64 // clipped window start in ticks (always == Bounds.Start)
	TickTo     uint64 // clipped window end in ticks (always == Bounds.End)
}

// Result is one query's answer.
type Result struct {
	TrackID uint32
	Samples []Matched
}

// Read returns the samples intersecting b, in ascending DTS order.
//
// Intersection rule for half-open intervals: sample [DTSStart, DTSEnd) is
// included iff DTSStart < b.End && DTSEnd > b.Start. The source byte span is
// reported per sample so callers can seek directly without a second lookup.
func Read(x *index.Index, b Bounds) (*Result, error) {
	if x == nil {
		return nil, fault.New(fault.CodeBadArgument, "nil index")
	}
	if b.End <= b.Start {
		return nil, fault.New(fault.CodeEmptyRange,
			"empty or inverted range [%d,%d) on track %d", b.Start, b.End, b.TrackID).
			AtTrack(b.TrackID)
	}
	entries, err := x.Entries(b.TrackID)
	if err != nil {
		return nil, err
	}
	res := &Result{TrackID: b.TrackID}
	// First sample whose end exceeds the window start.
	first := sort.Search(len(entries), func(i int) bool {
		return entries[i].DTSEnd > b.Start
	})
	for i := first; i < len(entries); i++ {
		e := entries[i]
		if e.DTSStart >= b.End {
			break // all later samples start at/after the exclusive end
		}
		if e.DTSEnd <= b.Start {
			continue
		}
		res.Samples = append(res.Samples, Matched{
			Entry:      e,
			SourceFrom: e.FileOffset,
			SourceTo:   e.FileOffset + uint64(e.Size),
			TickFrom:   b.Start,
			TickTo:     b.End,
		})
	}
	if len(res.Samples) == 0 {
		return nil, fault.New(fault.CodeEmptyRange,
			"no samples intersect [%d,%d) on track %d", b.Start, b.End, b.TrackID).
			AtTrack(b.TrackID)
	}
	return res, nil
}

// ReadMulti runs several bounds, rejecting duplicate track requests. Order in
// the result follows the input order; each per-track list is time-sorted.
func ReadMulti(x *index.Index, bounds []Bounds) ([]Result, error) {
	seen := map[uint32]bool{}
	out := make([]Result, 0, len(bounds))
	for _, b := range bounds {
		if seen[b.TrackID] {
			return nil, fault.New(fault.CodeDuplicateTrack,
				"duplicate range request for track %d", b.TrackID).AtTrack(b.TrackID)
		}
		seen[b.TrackID] = true
		res, err := Read(x, b)
		if err != nil {
			return nil, err
		}
		out = append(out, *res)
	}
	return out, nil
}

// SampleBytes copies the intersecting source bytes for m from r.
func SampleBytes(r interface {
	ReadAt(p []byte, off int64) (int, error)
}, m Matched) ([]byte, error) {
	buf := make([]byte, m.SourceTo-m.SourceFrom)
	if _, err := r.ReadAt(buf, int64(m.SourceFrom)); err != nil {
		return nil, fault.AtOffset(err, int64(m.SourceFrom))
	}
	return buf, nil
}
