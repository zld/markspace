package transform

import (
	"sort"

	"streamcheck/timeline"
)

// AlignConfig controls rendition alignment.
type AlignConfig struct {
	// MaxTickError is the largest allowed difference between rendition
	// segment starts/ends in common-clock ticks.
	MaxTickError int64
}

// DefaultAlignConfig allows exactly one common-clock tick of skew, matching
// the acceptance rule (maximum alignment error 1 tick).
func DefaultAlignConfig() AlignConfig { return AlignConfig{MaxTickError: 1} }

// Boundary is one shared cut point on the common clock.
type Boundary struct {
	Index       int
	CommonStart int64
	CommonEnd   int64
}

// AlignmentReport records how renditions were aligned.
type AlignmentReport struct {
	Boundaries    []Boundary
	MaxErrorTicks int64
	Rejected      bool
	RejectReason  string
	PerRendition  map[string][]Boundary
}

// keyframeStarts returns common-clock starts of every fragment whose first
// sample is a keyframe.
// keyframeStarts returns common-clock starts of every video fragment whose
// first sample is a keyframe. Audio fragments all carry the keyframe flag but
// are not cut points, so they are excluded by kind.
func keyframeStarts(frags []*timeline.MediaFragment) []int64 {
	var out []int64
	for _, f := range frags {
		if f.Kind != timeline.KindVideo {
			continue
		}
		if len(f.Samples) > 0 && f.Samples[0].Keyframe {
			out = append(out, f.CommonStart.Value)
		}
	}
	return out
}

// AlignRenditions forces every rendition onto one set of keyframe boundaries.
// A boundary is accepted only when all renditions have a keyframe start within
// MaxTickError of the reference time; otherwise alignment fails with the
// offending time range recorded.
func AlignRenditions(renditions map[string]*timeline.Rendition, cfg AlignConfig, bag *timeline.ErrorBag) AlignmentReport {
	rep := AlignmentReport{PerRendition: map[string][]Boundary{}}
	ids := make([]string, 0, len(renditions))
	starts := map[string][]int64{}
	for id, r := range renditions {
		ids = append(ids, id)
		starts[id] = keyframeStarts(r.Segments)
	}
	sort.Strings(ids)
	if len(ids) < 2 {
		rep.Rejected, rep.RejectReason = true, "alignment needs at least two renditions"
		bag.Add(timeline.NewError("", timeline.StageTransform, "align", -1, false, "%s", rep.RejectReason))
		return rep
	}

	// The reference rendition is the first sorted id; boundaries are its
	// keyframe starts, matched to every other rendition.
	ref := ids[0]
	refStarts := starts[ref]
	maxErr := int64(0)
	for bi, refStart := range refStarts {
		perRend := map[string]int64{}
		var end int64
		for _, id := range ids {
			idx := sort.Search(len(starts[id]), func(i int) bool { return starts[id][i] >= refStart })
			if idx >= len(starts[id]) {
				rep.Rejected = true
				rep.RejectReason = "rendition " + id + " has no keyframe near common tick " + itoa(refStart)
				bag.Add(timeline.NewError(id, timeline.StageTransform, "align", -1, false, "%s", rep.RejectReason))
				return rep
			}
			err := starts[id][idx] - refStart
			if err < 0 {
				err = -err
			}
			if err > maxErr {
				maxErr = err
			}
			if err > cfg.MaxTickError {
				rep.Rejected = true
				rep.RejectReason = "boundary " + itoa(int64(bi)) + " rendition " + id +
					" skew " + itoa(err) + " ticks exceeds " + itoa(cfg.MaxTickError)
				bag.Add(timeline.NewError(id, timeline.StageTransform, "align", -1, false, "%s", rep.RejectReason))
				return rep
			}
			perRend[id] = starts[id][idx]
			// Boundary end is the CommonEnd of the matched video fragment.
			if id == ref {
				for _, f := range renditions[id].Segments {
					if f.Kind == timeline.KindVideo && f.CommonStart.Value == refStart {
						end = f.CommonEnd.Value
						break
					}
				}
			}
		}
		b := Boundary{Index: bi, CommonStart: refStart, CommonEnd: end}
		rep.Boundaries = append(rep.Boundaries, b)
		for id, s := range perRend {
			rep.PerRendition[id] = append(rep.PerRendition[id], Boundary{Index: bi, CommonStart: s, CommonEnd: end})
		}
	}
	rep.MaxErrorTicks = maxErr
	return rep
}
