// Package align turns scanned timelines into a segment plan.
//
// A segment plan cuts every video rendition at composition times where all
// renditions have a sync sample ("common keyframes"), so the start and end of
// each segment coincide across bitrates within one tick. When the renditions
// share no such boundary inside the requested range the aligner fails with a
// structured error naming the range instead of inventing a cut.
package align

import (
	"sort"

	"mediasync/internal/clock"
	"mediasync/internal/mp4"
	"mediasync/internal/mserr"
)

// Limits bounds alignment work.
type Limits struct {
	// MaxRenditions is the largest number of video tracks accepted.
	MaxRenditions int
	// MaxSegments is the largest segment count produced.
	MaxSegments int
}

// DefaultLimits returns delivery-sized defaults.
func DefaultLimits() Limits {
	return Limits{MaxRenditions: 32, MaxSegments: 10000}
}

// Rendition is one video tile in the alignment.
type Rendition struct {
	// Name is the logical name, e.g. "video:1".
	Name string
	// Keyframes are composition ticks of sync samples, ascending.
	Keyframes []int64
	// Start and End bound the rendition's available media in ticks.
	Start int64
	End   int64
}

// Segment is one planned cut shared by every rendition.
type Segment struct {
	// Number is one-based.
	Number int
	Start  int64
	End    int64
	// Duration is End-Start.
	Duration int64
}

// DriftReport records how much a track's clock was corrected during
// alignment.
type DriftReport struct {
	Track string
	// Samples is the number of correction points used.
	Samples int
	// Scale is the fitted scale as a rational string.
	Scale string
	// TotalAbsTicks is the summed absolute correction in ticks.
	TotalAbsTicks int64
}

// Plan is the alignment result.
type Plan struct {
	Segments []Segment
	Drift    []DriftReport
	// Start and End bound the planned range in ticks.
	Start int64
	End   int64
}

// BoundaryError reports renditions whose keyframes never coincide.
type BoundaryError struct {
	Start, End int64
	Tracks     []string
}

// BuildPlan cuts renditions at shared keyframes.
//
// rangeStart and rangeEnd bound the requested output range in ticks. A cut is
// placed at every keyframe time present in *all* renditions, plus the range
// boundaries when they coincide with a keyframe or when at least two shared
// cuts exist. The plan always starts at rangeStart and ends at rangeEnd; the
// first and last segments may therefore be shorter than the common cut
// interval. Every segment boundary lies on a shared keyframe (or the range
// bound), so per-rendition start/end times agree to the tick.
func BuildPlan(rends []Rendition, rangeStart, rangeEnd int64, lim Limits) (*Plan, error) {
	if len(rends) == 0 {
		return nil, mserr.New(mserr.InvalidRange, "align.plan", "no renditions")
	}
	if lim.MaxRenditions <= 0 || len(rends) > lim.MaxRenditions {
		return nil, mserr.New(mserr.OutOfBounds, "align.plan", "rendition count %d exceeds limit %d", len(rends), lim.MaxRenditions)
	}
	if len(rends) == 1 {
		// A single rendition still needs keyframes to cut.
		if len(rends[0].Keyframes) == 0 {
			return nil, mserr.New(mserr.NoCommonKeyframe, "align.plan",
				"rendition %s has no keyframes", rends[0].Name).WithRange(rangeStart, rangeEnd)
		}
	}
	if rangeEnd <= rangeStart {
		return nil, mserr.New(mserr.InvalidRange, "align.plan", "range end %d not after start %d", rangeEnd, rangeStart)
	}
	// Every segment boundary must be a keyframe shared by all renditions.
	// Restrict the shared set to the requested range (inclusive on both
	// ends) and cut between consecutive shared keyframes.
	shared := intersectKeyframes(rends)
	bounds := make([]int64, 0, len(shared))
	for _, k := range shared {
		if k >= rangeStart && k <= rangeEnd {
			bounds = append(bounds, k)
		}
	}
	if len(bounds) < 2 {
		return nil, mserr.New(mserr.NoCommonKeyframe, "align.plan",
			"renditions %s share fewer than two keyframes inside [%d,%d]", namesOf(rends), rangeStart, rangeEnd).
			WithRange(rangeStart, rangeEnd)
	}
	if lim.MaxSegments > 0 && len(bounds)-1 > lim.MaxSegments {
		return nil, mserr.New(mserr.OutOfBounds, "align.plan", "segment count %d exceeds limit %d", len(bounds)-1, lim.MaxSegments)
	}
	segs := make([]Segment, 0, len(bounds)-1)
	for i := 0; i+1 < len(bounds); i++ {
		if bounds[i+1] <= bounds[i] {
			continue
		}
		segs = append(segs, Segment{
			Number: len(segs) + 1, Start: bounds[i], End: bounds[i+1],
			Duration: bounds[i+1] - bounds[i],
		})
	}
	return &Plan{Segments: segs, Start: bounds[0], End: bounds[len(bounds)-1]}, nil
}

// SharedKeyframes returns the sorted keyframe times common to every
// rendition. It is exported so callers can choose a range end that is itself
// a shared cut.
func SharedKeyframes(rends []Rendition) []int64 { return intersectKeyframes(rends) }

// intersectKeyframes returns the sorted keyframe times common to every
// rendition.
func intersectKeyframes(rends []Rendition) []int64 {
	// Start from the rendition with the fewest keyframes.
	smallest := 0
	for i := 1; i < len(rends); i++ {
		if len(rends[i].Keyframes) < len(rends[smallest].Keyframes) {
			smallest = i
		}
	}
	sets := make([]map[int64]struct{}, len(rends))
	for i, r := range rends {
		if i == smallest {
			continue
		}
		m := make(map[int64]struct{}, len(r.Keyframes))
		for _, k := range r.Keyframes {
			m[k] = struct{}{}
		}
		sets[i] = m
	}
	var out []int64
	for _, k := range rends[smallest].Keyframes {
		ok := true
		for i := range rends {
			if i == smallest {
				continue
			}
			if _, has := sets[i][k]; !has {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func namesOf(rends []Rendition) []string {
	out := make([]string, len(rends))
	for i, r := range rends {
		out[i] = r.Name
	}
	return out
}

// RenditionFromTrack builds a Rendition from a scanned video timeline,
// applying an optional drift model to composition times and to the reported
// track extent.
func RenditionFromTrack(track *mp4.Track, drift *clock.DriftModel) (Rendition, DriftReport, error) {
	if track.Kind != mp4.KindVideo {
		return Rendition{}, DriftReport{}, mserr.New(mserr.InvalidSample, "align.rendition",
			"track %s is not video", track.Name).WithTrack(track.Name)
	}
	if len(track.Samples) == 0 {
		return Rendition{}, DriftReport{}, mserr.New(mserr.InvalidSample, "align.rendition",
			"track %s has no samples", track.Name).WithTrack(track.Name)
	}
	rep := DriftReport{Track: track.Name}
	var start, end int64
	for i := range track.Samples {
		s := track.Samples[i]
		comp := s.Composition
		if drift != nil {
			v, err := drift.Correct(comp)
			if err != nil {
				return Rendition{}, DriftReport{}, err
			}
			if i == 0 {
				rep.Scale = drift.Scale()
			}
			rep.Samples++
			rep.TotalAbsTicks += abs64(v - comp)
			comp = v
		}
		if i == 0 || comp < start {
			start = comp
		}
		e := comp + s.Duration
		if e > end {
			end = e
		}
	}
	var keys []int64
	for i := range track.Samples {
		s := track.Samples[i]
		if !s.Keyframe {
			continue
		}
		k := s.Composition
		if drift != nil {
			v, err := drift.Correct(k)
			if err != nil {
				return Rendition{}, DriftReport{}, err
			}
			k = v
		}
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return Rendition{Name: track.Name, Keyframes: keys, Start: start, End: end}, rep, nil
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
