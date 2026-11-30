// Package timeline maps parsed container tracks and RTP streams onto a stable
// output timeline. Edit intervals are half-open and transition ownership is a
// fixed rule so the same input always yields an identical mapping.
package timeline

import (
	"mediarc/internal/demux"
	"mediarc/internal/media"
)

// MappedItem is one sample placed on the output timeline with full provenance.
type MappedItem struct {
	SourceFile   string
	SourceTrack  uint32
	SourceSample uint32 // index within the source track
	TargetTrack  uint32 // stable output track ID
	// MediaTicks/Duration are in the source track's media time scale.
	MediaTicks int64
	Duration   int64
	// MovieTicks is the presentation position in the movie time scale.
	MovieTicks int64
	Sync       bool
	// TransitionSide records ownership at an edit boundary: 0 interior,
	// -1 outgoing segment, +1 incoming segment.
	TransitionSide int
	// SrcRange preserves the exact source bytes for byte-diff verification.
	SrcRange media.ByteRange
	Payload  []byte
}

// Mapping is the deterministic projection of one container.
type Mapping struct {
	SourceFile  string
	MovieScale  uint32
	Tracks      []TrackMapping
	Items       []MappedItem
	Transitions []demux.Transition
}

// TrackMapping pairs a stable source track ID with its output track.
type TrackMapping struct {
	SourceTrack uint32
	TargetTrack uint32
	Kind        media.Kind
	CodecType   string
	Timescale   uint32
	SampleCount int
}

// MapContainer projects every track's samples onto a movie-time timeline.
// Track IDs are preserved 1:1 as the stable mapping key; sample order, duration
// and the captured codec configuration are carried through untouched.
func MapContainer(c *demux.Container) (*Mapping, error) {
	if c == nil {
		return nil, media.NewError(media.StageTransform, media.CodeCorruptHeader,
			"nil container")
	}
	m := &Mapping{SourceFile: c.Path, MovieScale: c.MovieScale}
	for _, tr := range c.Tracks {
		tm := TrackMapping{
			SourceTrack: tr.TrackID,
			TargetTrack: tr.TrackID, // stable identity preserved
			Kind:        tr.Kind,
			CodecType:   tr.CodecType,
			Timescale:   tr.Timescale,
			SampleCount: len(tr.Samples),
		}
		m.Tracks = append(m.Tracks, tm)
		m.Transitions = append(m.Transitions, tr.Transitions...)

		from := media.Timescale(tr.Timescale)
		to := media.Timescale(c.MovieScale)

		// Without an edit list, the whole track is one identity segment.
		segments := effectiveSegments(tr)
		var mediaCursor int64
		for idx, s := range tr.Samples {
			startMedia := mediaCursor
			endMedia := mediaCursor + int64(s.Duration)
			side := transitionSide(tr, startMedia)
			included, movieStart, err := projectSegment(segments, startMedia, endMedia, from, to)
			if err != nil {
				return nil, err
			}
			mediaCursor = endMedia
			if !included {
				continue // sample fully outside every edit segment
			}
			m.Items = append(m.Items, MappedItem{
				SourceFile:     c.Path,
				SourceTrack:    tr.TrackID,
				SourceSample:   s.Index,
				TargetTrack:    tr.TrackID,
				MediaTicks:     startMedia,
				Duration:       int64(s.Duration),
				MovieTicks:     movieStart,
				Sync:           s.Sync,
				TransitionSide: side,
				SrcRange:       s.SrcRange,
				Payload:        s.Payload,
			})
			_ = idx
		}
	}
	return m, nil
}

// mediaSegment is a normalized half-open media interval [Start,End).
type mediaSegment struct {
	Start int64
	End   int64
	Movie int64 // movie-time start of this segment
	Empty bool
}

// effectiveSegments converts edit points to media-axis segments; when no edit
// list exists the entire media timeline is one segment.
func effectiveSegments(tr *demux.Track) []mediaSegment {
	if len(tr.Edits) == 0 {
		return []mediaSegment{{Start: 0, End: tr.Duration, Movie: 0, Empty: false}}
	}
	var segs []mediaSegment
	var movieCursor int64
	for _, e := range tr.Edits {
		if e.Empty {
			movieCursor = e.MovieEnd
			continue
		}
		segs = append(segs, mediaSegment{
			Start: e.MediaStart, End: e.MediaEnd, Movie: movieCursor,
		})
		movieCursor = e.MovieEnd
	}
	if len(segs) == 0 {
		return []mediaSegment{{Start: 0, End: tr.Duration, Movie: 0, Empty: false}}
	}
	return segs
}

// projectSegment reports whether a half-open sample interval falls inside an
// edit segment and returns its movie-time start, converted without float math.
func projectSegment(segs []mediaSegment, startMedia, endMedia int64,
	from, to media.Rational) (bool, int64, error) {
	for _, seg := range segs {
		// Half-open inclusion: sample begins at or after seg.Start and begins
		// strictly before seg.End. A sample exactly on seg.End is incoming to
		// the next segment and excluded from this one.
		if startMedia >= seg.Start && startMedia < seg.End {
			// seg.Movie is already expressed in movie time-scale ticks; only
			// the media-relative offset needs rescaling.
			rel, err := media.Convert(startMedia-seg.Start, from, to)
			if err != nil {
				return false, 0, err
			}
			movie, overflow := media.Add64(seg.Movie, rel)
			if overflow {
				return false, 0, media.NewError(media.StageTransform, media.CodeOverflow,
					"movie time accumulation")
			}
			return true, movie, nil
		}
	}
	return false, 0, nil
}

// transitionSide applies the fixed ownership rule: a sample whose media start
// is exactly on a transition boundary belongs to the incoming segment (+1);
// any earlier sample on the outgoing side of a boundary is marked -1.
func transitionSide(tr *demux.Track, startMedia int64) int {
	side := 0
	for _, t := range tr.Transitions {
		switch {
		case startMedia == t.Boundary:
			return 1 // incoming, fixed rule takes precedence
		case startMedia < t.Boundary && side == 0:
			side = -1 // outgoing side of this boundary
		}
	}
	return side
}
