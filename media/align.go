package media

import (
	"errors"
	"fmt"
	"sort"

	"mediad/timeline"
)

// Representation is one bitrate rendition of the same programme material.
type Representation struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	TrackID   uint32 `json:"track_id"`
	Timescale uint32 `json:"timescale"`
	FrameDur  uint64 `json:"frame_duration_ticks"`
	Segments  []Cut  `json:"segments"`
}

// Cut is one fragment of a representation, expressed in seconds so that
// different track timescales compare without conversion loss.
type Cut struct {
	Index    int               `json:"index"`
	Start    timeline.Rational `json:"start"`
	End      timeline.Rational `json:"end"`
	Keyframe bool              `json:"keyframe"`
	MoofOff  int64             `json:"moof_off"`
	ByteLen  int64             `json:"byte_len"`
	// Source carries the fragment base decode tick for traceability.
	SourceTick uint64 `json:"source_tick"`
}

// SegmentPlan is one aligned row of the manifest: a shared time range plus the
// per-representation byte ranges that cover it.
type SegmentPlan struct {
	Index   int               `json:"index"`
	Start   timeline.Rational `json:"start"`
	End     timeline.Rational `json:"end"`
	Members map[string]Cut    `json:"members"`
	Digest  string            `json:"digest"`
	Issues  []timeline.Issue  `json:"issues,omitempty"`
}

// AlignOptions tunes cut-point selection.
type AlignOptions struct {
	// MaxFrameSlack is the largest allowed difference between a representation's
	// cut and the plan cut, measured in the representation's own frames.
	MaxFrameSlack int
}

// ErrBoundaryMissing reports a representation that cannot honour a cut because
// it has no keyframe there.
var ErrBoundaryMissing = errors.New("media: segment boundary missing in representation")

// AlignRepresentations builds a common cut list and snaps every
// representation onto it.
//
// The cut grid is taken from the reference representation (the first one) so a
// rendition that intentionally carries extra keyframes cannot introduce cut
// points the others must meet. A representation contributes a member to a plan
// row when it has a keyframe within MaxFrameSlack of the row start; otherwise
// the row records a fatal issue naming that representation. No representation
// is shifted by more than one of its own frames, and none is dropped silently.
func AlignRepresentations(reps []Representation, opts AlignOptions) ([]SegmentPlan, timeline.Issues, error) {
	var issues timeline.Issues
	if len(reps) == 0 {
		return nil, issues, errors.New("media: no representations to align")
	}
	slack := opts.MaxFrameSlack
	if slack <= 0 {
		slack = 1
	}
	// Reject inputs that cannot represent a frame duration: without it the
	// one-frame tolerance is undefined.
	for _, r := range reps {
		if r.Timescale == 0 {
			return nil, issues, fmt.Errorf("media: representation %q has zero timescale", r.Name)
		}
		if r.FrameDur == 0 {
			return nil, issues, fmt.Errorf("media: representation %q has unknown frame duration", r.Name)
		}
		if len(r.Segments) == 0 {
			issues.Add(timeline.NewIssue(timeline.CodeManifestAbsent, timeline.SeverityFatal,
				timeline.SourceLoc{Path: r.Path, Track: r.Name},
				"representation %q has no fragments", r.Name))
		}
	}
	if issues.Fatal() {
		return nil, issues, nil
	}

	ref := reps[0]
	var cands []timeline.Rational
	for _, c := range ref.Segments {
		if c.Keyframe {
			cands = append(cands, c.Start)
		}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].Cmp(cands[j]) < 0 })
	if len(cands) == 0 {
		return nil, issues, errors.New("media: reference representation has no keyframe cuts")
	}

	plans := make([]SegmentPlan, 0, len(cands))
	for i, cut := range cands {
		plan := SegmentPlan{Index: i, Start: cut, Members: map[string]Cut{}}
		if i+1 < len(cands) {
			plan.End = cands[i+1]
		} else {
			// The final row ends at the latest representation end so that a
			// longer tail is not truncated.
			end := cut
			for _, r := range reps {
				if last := r.Segments[len(r.Segments)-1]; last.End.Cmp(end) > 0 {
					end = last.End
				}
			}
			plan.End = end
		}
		for _, r := range reps {
			c, ok, err := snapCut(r, cut, slack)
			if err != nil {
				return nil, issues, err
			}
			if !ok {
				iss := timeline.NewIssue(timeline.CodeManifestAbsent, timeline.SeverityFatal,
					timeline.SourceLoc{Path: r.Path, Track: r.Name},
					"representation %q has no keyframe within %d frame(s) of %s",
					r.Name, slack, cut)
				plan.Issues = append(plan.Issues, iss)
				issues.Add(iss)
				continue
			}
			plan.Members[r.Name] = c
		}
		plans = append(plans, plan)
	}
	return plans, issues, nil
}

// snapCut finds the keyframe fragment of r nearest to target and returns it
// only if the distance is within slack frames.
func snapCut(r Representation, target timeline.Rational, slack int) (Cut, bool, error) {
	frame := timeline.Rational{Num: int64(r.FrameDur), Den: int64(r.Timescale)}
	limit, err := frame.MulInt(int64(slack))
	if err != nil {
		return Cut{}, false, err
	}
	best := -1
	var bestDist timeline.Rational
	for i, c := range r.Segments {
		if !c.Keyframe {
			continue
		}
		dist, err := c.Start.Sub(target)
		if err != nil {
			return Cut{}, false, err
		}
		dist = dist.Abs()
		if best < 0 || dist.Cmp(bestDist) < 0 {
			best, bestDist = i, dist
		}
	}
	if best < 0 {
		return Cut{}, false, nil
	}
	if bestDist.Cmp(limit) > 0 {
		return Cut{}, false, nil
	}
	return r.Segments[best], true, nil
}

// FrameError reports the largest per-representation cut offset from the plan,
// in frames, for verifying the one-frame tolerance claim.
func FrameError(plan SegmentPlan, reps []Representation) (map[string]float64, error) {
	out := map[string]float64{}
	byName := map[string]Representation{}
	for _, r := range reps {
		byName[r.Name] = r
	}
	for name, cut := range plan.Members {
		r, ok := byName[name]
		if !ok {
			return nil, fmt.Errorf("media: plan names unknown representation %q", name)
		}
		dist, err := cut.Start.Sub(plan.Start)
		if err != nil {
			return nil, err
		}
		frames, err := dist.Mul(timeline.Rational{Num: int64(r.Timescale), Den: int64(r.FrameDur)})
		if err != nil {
			return nil, err
		}
		out[name] = frames.Float()
	}
	return out, nil
}
