// Package track validates how tracks map onto a container timeline.
//
// Every mapping is expressed in the unified integer tick base. The rules the
// kernel enforces are:
//
//   - no required track may be absent,
//   - a sample may be claimed by exactly one mapping (no duplicate mapping),
//   - timestamps must not go backwards within a track,
//   - a slice must lie wholly inside the sample it names,
//   - rescaling into the unified time base rounds down and the largest
//     alignment error stays below one tick.
package track

import (
	"fmt"
	"sort"

	"media-check/internal/clock"
	"media-check/internal/container"
	"media-check/internal/fault"
)

// UnifiedScale is the tick base shared by segments, manifests and checks.
const UnifiedScale clock.Scale = 90000

// Mapping declares that sample Sample begins at Offset within the track.
type Mapping struct {
	TrackID   uint32
	Sample    int
	Offset    int64
	Size      int64
	Timestamp uint64 // track ticks
	Duration  uint32 // track ticks
}

// Slice is a byte range of an artifact that must be attributed to one sample.
type Slice struct {
	TrackID uint32
	Offset  int64
	Size    int64
}

// Limits bound validation work.
type Limits struct {
	MaxTracks int
	MaxSlices int
}

// DefaultLimits apply when zero.
var DefaultLimits = Limits{MaxTracks: 16, MaxSlices: 1 << 20}

// SampleTime is a sample's presentation time in the unified base.
type SampleTime struct {
	TrackID   uint32
	Sample    int
	Timestamp clock.Ticks
	Duration  clock.Ticks
}

// Timeline is the validated result.
type Timeline struct {
	Scale         clock.Scale
	Samples       []SampleTime
	MaxAlignError clock.MicroTicks
	Conversions   int64
}

// Validate checks the required tracks, the mappings and the slices.
func Validate(file *container.File, required []uint32, mappings []Mapping, slices []Slice, limits Limits) (*Timeline, error) {
	if limits.MaxTracks <= 0 {
		limits.MaxTracks = DefaultLimits.MaxTracks
	}
	if limits.MaxSlices <= 0 {
		limits.MaxSlices = DefaultLimits.MaxSlices
	}
	byID := make(map[uint32]container.Track, len(file.Tracks))
	for _, t := range file.Tracks {
		if _, dup := byID[t.TrackID]; dup {
			return nil, fault.New(fault.CodeTrackDuplicate, t.Offset,
				"track id %d appears more than once", t.TrackID)
		}
		byID[t.TrackID] = t
	}
	if len(file.Tracks) > limits.MaxTracks {
		return nil, fault.New(fault.CodeTrackTooMany, file.Tracks[limits.MaxTracks].Offset,
			"%d tracks exceed limit %d", len(file.Tracks), limits.MaxTracks)
	}
	for _, id := range required {
		if _, ok := byID[id]; !ok {
			return nil, fault.New(fault.CodeTrackMissing, file.MoovOffset,
				"required track %d is absent (%d tracks present)", id, len(file.Tracks))
		}
	}

	tl := &Timeline{Scale: UnifiedScale}
	claimed := make(map[[2]int]bool, len(mappings))
	convs := make(map[uint32]*clock.Converter)
	for _, m := range mappings {
		t, ok := byID[m.TrackID]
		if !ok {
			return nil, fault.New(fault.CodeTrackMissing, -1, "mapping names absent track %d", m.TrackID)
		}
		if m.Sample < 0 || m.Sample >= len(t.Samples) {
			return nil, fault.New(fault.CodeTrackSliceOutOfRange, -1,
				"mapping names sample %d of track %d, which has %d samples",
				m.Sample, m.TrackID, len(t.Samples))
		}
		key := [2]int{int(m.TrackID), m.Sample}
		if claimed[key] {
			return nil, fault.New(fault.CodeTrackDuplicate, m.Offset,
				"sample %d of track %d is mapped twice", m.Sample, m.TrackID)
		}
		claimed[key] = true
		s := t.Samples[m.Sample]
		if m.Offset != s.Offset || (m.Size != 0 && m.Size != int64(s.Size)) {
			return nil, fault.New(fault.CodeTrackSliceOutOfRange, m.Offset,
				"mapping [%d,%d) does not match sample %d [%d,%d)",
				m.Offset, m.Offset+m.Size, m.Sample, s.Offset, s.Offset+int64(s.Size))
		}
	}

	// Timelines, one converter per track so per-track error stays attributable.
	for _, t := range file.Tracks {
		conv, err := clock.NewConverter(clock.Scale(t.Timescale), UnifiedScale)
		if err != nil {
			return nil, fault.New(fault.CodeTrackBadTimescale, t.Offset, "%v", err)
		}
		convs[t.TrackID] = conv
		var prev uint64
		for i, s := range t.Samples {
			if i > 0 && s.Timestamp < prev {
				return nil, fault.New(fault.CodeTrackTimeRegression, s.Offset,
					"sample %d timestamp %d precedes %d", i, s.Timestamp, prev)
			}
			prev = s.Timestamp
			tl.Samples = append(tl.Samples, SampleTime{
				TrackID: t.TrackID, Sample: i,
				Timestamp: conv.Convert(clock.Ticks(s.Timestamp)),
				Duration:  conv.Convert(clock.Ticks(s.Duration)),
			})
			if !conv.WithinOneTick() {
				return nil, fault.New(fault.CodeTrackSliceOutOfRange, s.Offset,
					"rescale error %d microticks exceeds one tick", conv.MaxAlignmentError())
			}
		}
	}
	for _, c := range convs {
		if c.MaxAlignmentError() > tl.MaxAlignError {
			tl.MaxAlignError = c.MaxAlignmentError()
		}
		tl.Conversions += c.Conversions()
	}

	if len(slices) > limits.MaxSlices {
		return nil, fault.New(fault.CodeTrackSliceOutOfRange, -1,
			"%d slices exceed limit %d", len(slices), limits.MaxSlices)
	}
	for _, sl := range slices {
		t, ok := byID[sl.TrackID]
		if !ok {
			return nil, fault.New(fault.CodeTrackMissing, -1, "slice names absent track %d", sl.TrackID)
		}
		owner, found := ownerOf(t, sl)
		if !found {
			return nil, fault.New(fault.CodeTrackSliceOutOfRange, sl.Offset,
				"slice [%d,%d) is not contained in any sample of track %d",
				sl.Offset, sl.Offset+sl.Size, sl.TrackID)
		}
		if sl.Offset < owner.Offset || sl.Offset+sl.Size > owner.Offset+int64(owner.Size) {
			return nil, fault.New(fault.CodeTrackSliceOutOfRange, sl.Offset,
				"slice [%d,%d) escapes sample %d [%d,%d)",
				sl.Offset, sl.Offset+sl.Size, owner.Index, owner.Offset,
				owner.Offset+int64(owner.Size))
		}
	}
	return tl, nil
}

// ownerOf returns the sample containing the first byte of the slice.
func ownerOf(t container.Track, sl Slice) (container.Sample, bool) {
	i := sort.Search(len(t.Samples), func(i int) bool {
		s := t.Samples[i]
		return s.Offset+int64(s.Size) > sl.Offset
	})
	if i >= len(t.Samples) {
		return container.Sample{}, false
	}
	return t.Samples[i], true
}

// MaxAlignmentPerTick returns the largest alignment error in microticks.
func (t *Timeline) MaxAlignmentPerTick() float64 {
	return float64(t.MaxAlignError) / float64(clock.MicroTicksPerTick)
}

// String summarizes the timeline for terminal output.
func (t *Timeline) String() string {
	return fmt.Sprintf("samples=%d scale=%d max-align-error=%d microticks",
		len(t.Samples), t.Scale, t.MaxAlignError)
}
