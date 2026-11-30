// Package timeline composes parsed tracks onto the shared integer-tick
// time base. Sample timestamps are floored to ticks; the maximum sub-tick
// alignment error is reported. Frames with identical boundary ticks are
// ordered stably by track index, then sample index.
package timeline

import (
	"sort"

	"mediapack/internal/clock"
	"mediapack/internal/ingest"
	"mediapack/internal/model"
)

// MaxDimension caps input frame geometry.
const MaxDimension = 4096

// FrameRef is one composed output frame.
type FrameRef struct {
	Seq        uint32 `json:"seq"`
	Tick       uint64 `json:"tick"`
	TrackIndex int    `json:"trackIndex"`
	TrackID    uint32 `json:"trackID"`
	SampleIdx  uint32 `json:"sampleIdx"`
}

// Composition is the composed timeline: an ordered frame plan plus the
// worst alignment error observed during timescale conversion.
type Composition struct {
	Frames      []FrameRef       `json:"frames"`
	MaxAlignErr clock.AlignError `json:"maxAlignErr"`
	EndTick     uint64           `json:"endTick"`
}

// Compose builds the frame plan from all video tracks. Audio tracks are
// handled by the audio subsystem and ignored here.
func Compose(tracks []*ingest.TrackMeta) (*Composition, error) {
	c := &Composition{}
	var maxErr clock.MaxAlign
	for ti, t := range tracks {
		if t.Kind != ingest.KindVideo {
			continue
		}
		if t.Width > MaxDimension || t.Height > MaxDimension {
			return nil, model.New(model.CodeOutOfRange, "timeline:track", -1,
				"track %d geometry %dx%d exceeds %d", t.TrackID, t.Width, t.Height, MaxDimension)
		}
		if t.Timescale == 0 {
			return nil, model.New(model.CodeCorrupt, "timeline:track", -1,
				"track %d has zero timescale", t.TrackID)
		}
		var units uint64
		var sample uint32
		for _, run := range t.Timing {
			for i := uint32(0); i < run.Count; i++ {
				tick, rem := clock.ToTicks(units, t.Timescale)
				maxErr.Observe(rem, uint64(t.Timescale))
				c.Frames = append(c.Frames, FrameRef{
					Tick: tick, TrackIndex: ti, TrackID: t.TrackID, SampleIdx: sample,
				})
				units += uint64(run.Delta)
				sample++
			}
		}
		if end, _ := clock.ToTicks(units, t.Timescale); end > c.EndTick {
			c.EndTick = end
		}
	}
	// Stable order: boundary tick, then track index, then sample index.
	sort.SliceStable(c.Frames, func(i, j int) bool {
		a, b := c.Frames[i], c.Frames[j]
		if a.Tick != b.Tick {
			return a.Tick < b.Tick
		}
		if a.TrackIndex != b.TrackIndex {
			return a.TrackIndex < b.TrackIndex
		}
		return a.SampleIdx < b.SampleIdx
	})
	for i := range c.Frames {
		c.Frames[i].Seq = uint32(i)
	}
	c.MaxAlignErr = maxErr.Value()
	return c, nil
}
