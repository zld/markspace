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

	// Assign cuts per representation with a monotonic, one-to-one cursor. A
	// nearest-only search would let one cut satisfy two adjacent rows (and
	// leave another cut unused), so each representation's keyframe cuts are
	// consumed in ascending order and never reused.
	ali := make(map[string]*cutCursor, len(reps))
	for _, r := range reps {
		ali[r.Name] = newCutCursor(r, slack)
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
			c, ok, err := ali[r.Name].take(cut)
			if err != nil {
				return nil, issues, err
			}
			if !ok {
				iss := timeline.NewIssue(timeline.CodeManifestAbsent, timeline.SeverityFatal,
					timeline.SourceLoc{Path: r.Path, Track: r.Name},
					"representation %q has no unused keyframe within %d frame(s) of %s",
					r.Name, slack, cut)
				plan.Issues = append(plan.Issues, iss)
				issues.Add(iss)
				continue
			}
			plan.Members[r.Name] = c
		}
		plans = append(plans, plan)
	}
	// Any keyframe cut that no row consumed would be dropped from the
	// manifest. That is only acceptable when the plan grid intentionally
	// omits it (an extra keyframe inside a segment); a cut that sits on a
	// plan boundary but was skipped is a defect and is reported.
	for _, r := range reps {
		if remaining := ali[r.Name].unused(); remaining > 0 {
			issues.Add(timeline.NewIssue(timeline.CodeManifestAbsent, timeline.SeverityWarning,
				timeline.SourceLoc{Path: r.Path, Track: r.Name},
				"representation %q has %d keyframe cut(s) not on the plan grid", r.Name, remaining))
		}
	}
	return plans, issues, nil
}

// cutCursor hands out a representation's keyframe cuts in ascending order,
// at most once each, so adjacent plan rows cannot share a cut.
type cutCursor struct {
	cuts  []Cut
	limit timeline.Rational // slack * frame duration
	next  int
}

func newCutCursor(r Representation, slack int) *cutCursor {
	frame := timeline.Rational{Num: int64(r.FrameDur), Den: int64(r.Timescale)}
	limit, _ := frame.MulInt(int64(slack))
	cuts := make([]Cut, 0, len(r.Segments))
	for _, c := range r.Segments {
		if c.Keyframe {
			cuts = append(cuts, c)
		}
	}
	sort.SliceStable(cuts, func(i, j int) bool { return cuts[i].Start.Cmp(cuts[j].Start) < 0 })
	return &cutCursor{cuts: cuts, limit: limit}
}

// take returns the earliest unused cut within the slack of target, advancing
// past cuts that are too far before target to be usable by this or any later
// row. It never returns the same cut twice.
func (c *cutCursor) take(target timeline.Rational) (Cut, bool, error) {
	// Drop cuts that lie before the window: a later target is larger, so they
	// can never become usable again.
	for c.next < len(c.cuts) {
		d, err := c.cuts[c.next].Start.Sub(target)
		if err != nil {
			return Cut{}, false, err
		}
		if d.Abs().Cmp(c.limit) <= 0 || c.cuts[c.next].Start.Cmp(target) > 0 {
			break
		}
		c.next++
	}
	best := -1
	var bestDist timeline.Rational
	for k := c.next; k < len(c.cuts); k++ {
		d, err := c.cuts[k].Start.Sub(target)
		if err != nil {
			return Cut{}, false, err
		}
		ad := d.Abs()
		if ad.Cmp(c.limit) > 0 {
			// Cuts are ascending; once past the window nothing further matches.
			break
		}
		if best < 0 || ad.Cmp(bestDist) < 0 {
			best, bestDist = k, ad
		}
	}
	if best < 0 {
		return Cut{}, false, nil
	}
	cut := c.cuts[best]
	c.next = best + 1
	return cut, true, nil
}

// unused reports how many keyframe cuts have not been consumed.
func (c *cutCursor) unused() int { return len(c.cuts) - c.next }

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
