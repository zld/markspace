package mp4

import (
	"errors"
	"fmt"
	"sort"

	"medialab/internal/clock"
)

// Keyframe is one registered random-access point. Only samples marked as
// sync samples by the sample tables become keyframes.
type Keyframe struct {
	SampleIndex int
	DTS         int64
	CTS         int64
	Offset      int64
	Size        int64
	// ProgramStart is the exact program start time in movie ticks.
	ProgramStart clock.Rational
	HasProgram   bool
}

// Index is a read-only random-access index over one track.
type Index struct {
	TrackID     uint32
	Timescale   uint32
	Keyframes   []Keyframe
	SampleCount int
	// FirstDTS and EndDTS bound the decodable range in track ticks.
	FirstDTS int64
	EndDTS   int64
}

// BuildIndex derives the keyframe index for a track. It rejects tracks that
// claim sync samples without any decodable random-access point, duplicate
// sample numbers and non-monotonic decode times.
func BuildIndex(track *Track) (*Index, error) {
	idx := &Index{TrackID: track.ID, Timescale: track.Layout.Timescale, SampleCount: len(track.Samples)}
	if idx.Timescale == 0 {
		return nil, clock.Wrap(track.ID, track.TableOffsets.Stts, clock.StageIndex, "index",
			errors.New("track timescale is zero"))
	}
	if len(track.Samples) == 0 {
		return nil, clock.Wrap(track.ID, track.TableOffsets.Stts, clock.StageIndex, "index",
			errors.New("track has no samples"))
	}

	timeline := track.Timeline()
	var prevDTS int64
	seen := make(map[int]struct{}, len(track.Samples))
	for i := range track.Samples {
		s := &track.Samples[i]
		if _, dup := seen[s.Index]; dup {
			return nil, clock.Wrap(track.ID, s.Offset, clock.StageIndex, "index",
				fmt.Errorf("duplicate sample number %d", s.Index))
		}
		seen[s.Index] = struct{}{}
		if i > 0 && s.DTS < prevDTS {
			return nil, clock.Wrap(track.ID, s.Offset, clock.StageIndex, "index",
				fmt.Errorf("sample %d decode time %d precedes previous %d", s.Index, s.DTS, prevDTS))
		}
		prevDTS = s.DTS
	}
	idx.FirstDTS = track.Samples[0].DTS
	last := track.Samples[len(track.Samples)-1]
	end, err := clock.AddInt64(last.DTS, last.Duration)
	if err != nil {
		return nil, clock.Wrap(track.ID, last.Offset, clock.StageIndex, "index",
			fmt.Errorf("track end time overflows: %w", err))
	}
	idx.EndDTS = end

	for i := range track.Samples {
		s := &track.Samples[i]
		if !s.Sync {
			continue
		}
		kf := Keyframe{
			SampleIndex: s.Index,
			DTS:         s.DTS,
			CTS:         s.CTS,
			Offset:      s.Offset,
			Size:        s.Size,
		}
		if program, err := timeline.MediaToProgram(s.CTS); err == nil {
			kf.ProgramStart = program
			kf.HasProgram = true
		}
		idx.Keyframes = append(idx.Keyframes, kf)
	}
	if len(idx.Keyframes) == 0 {
		// A track that exposes no random access point cannot be cut; report
		// it instead of pretending every sample is decodable.
		return nil, clock.Wrap(track.ID, track.TableOffsets.Stss, clock.StageIndex, "index",
			errors.New("track has no decodable random access point"))
	}
	sort.Slice(idx.Keyframes, func(a, b int) bool {
		if idx.Keyframes[a].DTS != idx.Keyframes[b].DTS {
			return idx.Keyframes[a].DTS < idx.Keyframes[b].DTS
		}
		return idx.Keyframes[a].SampleIndex < idx.Keyframes[b].SampleIndex
	})
	return idx, nil
}

// PrevKeyframe returns the nearest keyframe whose decode time is <= dts.
// It returns clock.ErrNotFound when the query precedes every keyframe.
func (idx *Index) PrevKeyframe(dts int64) (Keyframe, error) {
	n := sort.Search(len(idx.Keyframes), func(i int) bool {
		return idx.Keyframes[i].DTS > dts
	})
	if n == 0 {
		return Keyframe{}, clock.Wrap(idx.TrackID, 0, clock.StageIndex, "prev_keyframe",
			fmt.Errorf("%w: no keyframe at or before dts %d (first keyframe dts %d)",
				clock.ErrNotFound, dts, idx.Keyframes[0].DTS))
	}
	return idx.Keyframes[n-1], nil
}

// KeyframeForProgram returns the keyframe with the greatest program start at
// or before the given program time in movie ticks.
//
// Program time is derived from composition time, which need not be monotone
// in decode order (B-frames), and some keyframes may map outside the edit
// list entirely. The search is therefore a linear scan over the keyframes
// that do have a program mapping, picking the latest qualifying one; it
// never returns a keyframe with no program mapping.
func (idx *Index) KeyframeForProgram(program clock.Rational) (Keyframe, error) {
	best := -1
	for i := range idx.Keyframes {
		kf := idx.Keyframes[i]
		if !kf.HasProgram {
			continue
		}
		if kf.ProgramStart.Cmp(program) > 0 {
			continue
		}
		if best < 0 || kf.ProgramStart.Cmp(idx.Keyframes[best].ProgramStart) > 0 {
			best = i
		}
	}
	if best < 0 {
		return Keyframe{}, clock.Wrap(idx.TrackID, 0, clock.StageIndex, "keyframe_for_program",
			fmt.Errorf("%w: no keyframe at or before program time %s", clock.ErrNotFound, program))
	}
	return idx.Keyframes[best], nil
}

// SampleAtOffset locates the sample containing a byte offset.
func (idx *Index) SampleAtOffset(track *Track, offset int64) (*Sample, error) {
	// Samples are ordered by chunk, so a linear scan is bounded by the
	// sample count already validated during parsing.
	for i := range track.Samples {
		s := &track.Samples[i]
		if offset >= s.Offset && offset < s.Offset+s.Size {
			return s, nil
		}
	}
	return nil, clock.Wrap(idx.TrackID, offset, clock.StageIndex, "sample_at_offset",
		fmt.Errorf("%w: no sample covers byte %d", clock.ErrNotFound, offset))
}
