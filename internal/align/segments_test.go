package align

import (
	"testing"

	"mediasync/internal/clock"
	"mediasync/internal/mp4"
	"mediasync/internal/mserr"
)

func rendition(name string, keys ...int64) Rendition {
	end := int64(0)
	if len(keys) > 0 {
		end = keys[len(keys)-1] + 90000
	}
	return Rendition{Name: name, Keyframes: keys, Start: 0, End: end}
}

func TestBuildPlanSharedCuts(t *testing.T) {
	rends := []Rendition{
		rendition("video:1", 0, 90000, 180000, 270000),
		rendition("video:2", 0, 90000, 180000, 270000),
	}
	plan, err := BuildPlan(rends, 0, 270000, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Segments) != 3 {
		t.Fatalf("segments=%d want 3", len(plan.Segments))
	}
	for i, s := range plan.Segments {
		if s.Number != i+1 {
			t.Fatalf("number=%d", s.Number)
		}
		if s.Duration != 90000 {
			t.Fatalf("segment %d duration %d", i, s.Duration)
		}
	}
	if plan.Segments[0].Start != 0 || plan.Segments[2].End != 270000 {
		t.Fatalf("plan bounds %+v", plan)
	}
}

func TestBuildPlanPartialOverlapUsesCommon(t *testing.T) {
	// Rendition 2 has an extra keyframe that rendition 1 lacks; it must not
	// become a cut.
	rends := []Rendition{
		rendition("video:1", 0, 90000, 180000),
		rendition("video:2", 0, 45000, 90000, 180000),
	}
	plan, err := BuildPlan(rends, 0, 180000, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Segments) != 2 {
		t.Fatalf("segments=%d want 2", len(plan.Segments))
	}
	for _, s := range plan.Segments {
		if s.Duration != 90000 {
			t.Fatalf("segment %+v", s)
		}
	}
}

func TestBuildPlanNoCommonKeyframe(t *testing.T) {
	rends := []Rendition{
		rendition("video:1", 0, 90000, 180000),
		rendition("video:2", 0, 45000, 135000),
	}
	_, err := BuildPlan(rends, 0, 180000, DefaultLimits())
	if !mserr.HasCode(err, mserr.NoCommonKeyframe) {
		t.Fatalf("expected NoCommonKeyframe, got %v", err)
	}
	e, _ := mserr.From(err)
	if !e.HasRange || e.RangeStart != 0 || e.RangeEnd != 180000 {
		t.Fatalf("range not reported: %+v", e)
	}
	if len(e.Msg) == 0 {
		t.Fatalf("message must list the range")
	}
}

func TestBuildPlanRangeExcludesAllCuts(t *testing.T) {
	// Only shared cut is at 0, but the range starts at 1000, so no cut lies
	// strictly inside.
	rends := []Rendition{rendition("a", 0, 90000), rendition("b", 0, 90000)}
	if _, err := BuildPlan(rends, 1000, 2000, DefaultLimits()); !mserr.HasCode(err, mserr.NoCommonKeyframe) {
		t.Fatalf("expected NoCommonKeyframe, got %v", err)
	}
}

func TestBuildPlanSingleRenditionNoKeys(t *testing.T) {
	rends := []Rendition{{Name: "a", Start: 0, End: 1000}}
	if _, err := BuildPlan(rends, 0, 1000, DefaultLimits()); !mserr.HasCode(err, mserr.NoCommonKeyframe) {
		t.Fatalf("expected NoCommonKeyframe, got %v", err)
	}
}

func TestBuildPlanRejectsBadLimits(t *testing.T) {
	rends := []Rendition{rendition("a", 0, 1), rendition("b", 0, 1)}
	lim := DefaultLimits()
	lim.MaxRenditions = 1
	if _, err := BuildPlan(rends, 0, 2, lim); !mserr.HasCode(err, mserr.OutOfBounds) {
		t.Fatalf("expected OutOfBounds, got %v", err)
	}
	if _, err := BuildPlan(rends, 10, 5, DefaultLimits()); !mserr.HasCode(err, mserr.InvalidRange) {
		t.Fatalf("expected InvalidRange, got %v", err)
	}
}

func TestBoundaryAlignmentWithinOneTick(t *testing.T) {
	// Build a plan and verify each rendition can start and end its segment
	// on the exact same tick (by construction). We assert the plan's
	// segments are contiguous and gap-free.
	rends := []Rendition{
		rendition("a", 0, 30000, 60000, 90000),
		rendition("b", 0, 30000, 60000, 90000),
	}
	plan, err := BuildPlan(rends, 0, 90000, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	prevEnd := plan.Start
	for _, s := range plan.Segments {
		if s.Start != prevEnd {
			t.Fatalf("gap at segment %d: %d != %d", s.Number, s.Start, prevEnd)
		}
		prevEnd = s.End
	}
	if prevEnd != 90000 {
		t.Fatalf("plan end %d", prevEnd)
	}
}

func TestRenditionFromTrackAppliesDrift(t *testing.T) {
	// Two renditions whose raw keyframes differ by a constant 2-tick drift.
	// Applying an exact drift model should make them coincide.
	base := []int64{0, 90000, 180000}
	rend1 := makeTrack("video:1", base, 0)
	rend2 := makeTrack("video:2", base, 2)

	m := clock.NewDrift(clock.Canonical)
	// Fit a model source -> corrected that subtracts a constant 2 ticks,
	// as a clock that runs 2 ticks ahead of the reference at all times.
	if err := m.Fit([]clock.DriftSample{{Source: 2, Ref: 0}, {Source: 180002, Ref: 180000}}); err != nil {
		t.Fatal(err)
	}
	r2, rep, err := RenditionFromTrack(rend2, m)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Samples == 0 {
		t.Fatalf("drift report unused")
	}
	r1, _, err := RenditionFromTrack(rend1, nil)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := BuildPlan([]Rendition{r1, r2}, 0, 180000, DefaultLimits())
	if err != nil {
		t.Fatalf("drift-corrected renditions should align: %v", err)
	}
	if len(plan.Segments) != 2 {
		t.Fatalf("segments=%d", len(plan.Segments))
	}
}

func makeTrack(name string, keys []int64, shift int64) *mp4.Track {
	tr := &mp4.Track{Name: name, Kind: mp4.KindVideo, ID: 1}
	num := 1
	for i, k := range keys {
		tr.Samples = append(tr.Samples, mp4.Sample{
			Number: num, Composition: k + shift, Decode: k + shift,
			Duration: 90000, Keyframe: true,
		})
		num++
		_ = i
	}
	return tr
}

func TestBuildPlanEndpointOnlyRange(t *testing.T) {
	// Both renditions share keyframes at 0 and 90000. A range of exactly
	// [0,90000] is bounded by shared keyframes, so it yields one valid
	// segment. A range with only one shared keyframe inside must fail.
	r := []Rendition{
		{Name: "a", Keyframes: []int64{0, 90000, 180000}, Start: 0, End: 270000},
		{Name: "b", Keyframes: []int64{0, 90000, 180000}, Start: 0, End: 270000},
	}
	plan, err := BuildPlan(r, 0, 90000, DefaultLimits())
	if err != nil {
		t.Fatalf("range bounded by shared keyframes: %v", err)
	}
	if len(plan.Segments) != 1 || plan.Segments[0].Start != 0 || plan.Segments[0].End != 90000 {
		t.Fatalf("plan=%+v", plan)
	}
	// A range containing only the single keyframe at 90000 cannot be cut.
	if _, err := BuildPlan(r, 90000, 90000, DefaultLimits()); !mserr.HasCode(err, mserr.InvalidRange) {
		t.Fatalf("expected InvalidRange for empty range, got %v", err)
	}
	if _, err := BuildPlan(r, 90001, 179999, DefaultLimits()); !mserr.HasCode(err, mserr.NoCommonKeyframe) {
		t.Fatalf("expected NoCommonKeyframe for keyframe-less range, got %v", err)
	}
}
