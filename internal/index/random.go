// Package index builds a random-access index over scanned container samples.
//
// Entries are sorted by (track id, media time ticks) so a range query is a
// binary search. Media time uses each track's own integer timescale; the
// package also exposes an exact rational conversion to canonical seconds via
// internal/clock, and rejects requests that cannot be represented exactly.
package index

import (
	"sort"

	"mediakernel/internal/clock"
	"mediakernel/internal/fault"
	"mediakernel/internal/mp4scan"
)

// Entry is one random-access record: where a sample lives and when it plays.
type Entry struct {
	TrackID    uint32
	SampleNo   uint32 // 1-based
	DTSStart   uint64 // track timescale ticks
	DTSEnd     uint64
	FileOffset uint64 // absolute source-file byte offset
	Size       uint32
	Keyframe   bool
}

// Index is the sorted, queryable sample index.
type Index struct {
	tracks map[uint32]*trackIndex
	order  []uint32 // track ids, ascending
}

type trackIndex struct {
	timescale uint32
	entries   []Entry // ascending DTSStart
}

// Build converts a scanned container into a random-access index.
func Build(c *mp4scan.Container) (*Index, error) {
	if c == nil || len(c.Tracks) == 0 {
		return nil, fault.New(fault.CodeEmptyInput, "no tracks to index")
	}
	idx := &Index{tracks: map[uint32]*trackIndex{}}
	for _, tr := range c.Tracks {
		if _, exists := idx.tracks[tr.ID]; exists {
			return nil, fault.New(fault.CodeDuplicateTrack,
				"track %d indexed twice", tr.ID).AtTrack(tr.ID)
		}
		if tr.Timescale == 0 {
			return nil, fault.New(fault.CodeCorruptBox,
				"track %d has zero timescale", tr.ID).AtTrack(tr.ID)
		}
		ti := &trackIndex{timescale: tr.Timescale, entries: make([]Entry, 0, len(tr.Samples))}
		for _, sm := range tr.Samples {
			ti.entries = append(ti.entries, Entry{
				TrackID:    tr.ID,
				SampleNo:   sm.Number,
				DTSStart:   sm.DTSStart,
				DTSEnd:     sm.DTSEnd,
				FileOffset: sm.FileOffset,
				Size:       sm.Size,
				Keyframe:   sm.Keyframe,
			})
		}
		// Sort defensively: the scanner already emits ordered samples, but
		// the index contract holds regardless of input ordering.
		sort.Slice(ti.entries, func(i, j int) bool {
			if ti.entries[i].DTSStart != ti.entries[j].DTSStart {
				return ti.entries[i].DTSStart < ti.entries[j].DTSStart
			}
			return ti.entries[i].SampleNo < ti.entries[j].SampleNo
		})
		idx.tracks[tr.ID] = ti
		idx.order = append(idx.order, tr.ID)
	}
	sort.Slice(idx.order, func(i, j int) bool { return idx.order[i] < idx.order[j] })
	return idx, nil
}

// TrackCount returns the number of indexed tracks.
func (x *Index) TrackCount() int { return len(x.order) }

// EntryCount returns the total number of indexed entries.
func (x *Index) EntryCount() int {
	n := 0
	for _, id := range x.order {
		n += len(x.tracks[id].entries)
	}
	return n
}

// Timescale returns the tick rate of one track.
func (x *Index) Timescale(trackID uint32) (uint32, error) {
	ti, ok := x.tracks[trackID]
	if !ok {
		return 0, fault.New(fault.CodeNoSuchTrack, "track %d not indexed", trackID).
			AtTrack(trackID)
	}
	return ti.timescale, nil
}

// Entries returns all entries of one track in ascending time order.
func (x *Index) Entries(trackID uint32) ([]Entry, error) {
	ti, ok := x.tracks[trackID]
	if !ok {
		return nil, fault.New(fault.CodeNoSuchTrack, "track %d not indexed", trackID).
			AtTrack(trackID)
	}
	return append([]Entry(nil), ti.entries...), nil
}

// OrderedTracks returns track ids in ascending order.
func (x *Index) OrderedTracks() []uint32 { return append([]uint32(nil), x.order...) }

// TicksToSeconds converts track ticks to exact rational seconds.
func (x *Index) TicksToSeconds(trackID uint32, ticks uint64) (clock.Rat, error) {
	ti, ok := x.tracks[trackID]
	if !ok {
		return clock.Rat{}, fault.New(fault.CodeNoSuchTrack, "track %d", trackID).
			AtTrack(trackID)
	}
	tl, err := clock.New(ti.timescale)
	if err != nil {
		return clock.Rat{}, err
	}
	return tl.ToSeconds(int64(ticks))
}

// SecondsToTicks converts exact rational seconds back to track ticks, failing
// with CodeUnrepresentable when the result is not integral.
func (x *Index) SecondsToTicks(trackID uint32, sec clock.Rat) (int64, error) {
	ti, ok := x.tracks[trackID]
	if !ok {
		return 0, fault.New(fault.CodeNoSuchTrack, "track %d", trackID).AtTrack(trackID)
	}
	tl, err := clock.New(ti.timescale)
	if err != nil {
		return 0, err
	}
	return tl.FromSeconds(sec)
}

// FindAt returns the entry playing at tick t (DTSStart <= t < DTSEnd).
func (x *Index) FindAt(trackID uint32, t uint64) (*Entry, error) {
	ti, ok := x.tracks[trackID]
	if !ok {
		return nil, fault.New(fault.CodeNoSuchTrack, "track %d", trackID).AtTrack(trackID)
	}
	i := sort.Search(len(ti.entries), func(i int) bool {
		return ti.entries[i].DTSEnd > t
	})
	if i >= len(ti.entries) || ti.entries[i].DTSStart > t {
		return nil, fault.New(fault.CodeEmptyRange,
			"no sample at tick %d on track %d", t, trackID).AtTrack(trackID)
	}
	e := ti.entries[i]
	return &e, nil
}
