package asset

import (
	"testing"

	"archivectl/internal/clock"
)

const s = clock.Second

func seg(program string, kind TrackKind, version string, a, b int64, digest string) TrackSegment {
	return TrackSegment{
		Program:   ProgramKey(program),
		Kind:      kind,
		VersionID: version,
		Interval:  Interval{Start: a, End: b},
		Digest:    digest,
	}
}

func TestMergeSingleVersionComplete(t *testing.T) {
	segs := []TrackSegment{
		seg("p1", TrackVideo, "v1", 0, 10*s, "d1"),
		seg("p1", TrackSubtitle, "v1", 0, 10*s, "c1"),
	}
	res := Merge(MergeInput{Program: "p1", Span: Interval{0, 10 * s}, Segments: segs})
	if !res.Complete {
		t.Fatalf("expected complete: conflicts=%v missing=%v", res.Conflicts, res.Missing)
	}
	if len(res.Selections) != 2 {
		t.Fatalf("selections=%v", res.Selections)
	}
	for _, sel := range res.Selections {
		if sel.Source != "only" || sel.VersionID != "v1" {
			t.Fatalf("selection=%+v", sel)
		}
	}
}

func TestMergeSequentialVersionsNoGap(t *testing.T) {
	segs := []TrackSegment{
		seg("p1", TrackVideo, "v1", 0, 5*s, "d1"),
		seg("p1", TrackVideo, "v2", 5*s, 10*s, "d2"),
	}
	res := Merge(MergeInput{Program: "p1", Span: Interval{0, 10 * s}, Kinds: []TrackKind{TrackVideo}, Segments: segs})
	if len(res.Missing) != 0 || len(res.Conflicts) != 0 {
		t.Fatalf("conflicts=%v missing=%v", res.Conflicts, res.Missing)
	}
	if len(res.Selections) != 2 || res.Selections[0].VersionID != "v1" || res.Selections[1].VersionID != "v2" {
		t.Fatalf("selections=%v", res.Selections)
	}
	if !res.Complete {
		t.Fatal("should be complete")
	}
}

func TestMergeReportsGap(t *testing.T) {
	segs := []TrackSegment{
		seg("p1", TrackVideo, "v1", 0, 4*s, "d1"),
		seg("p1", TrackVideo, "v2", 6*s, 10*s, "d2"),
	}
	res := Merge(MergeInput{Program: "p1", Span: Interval{0, 10 * s}, Kinds: []TrackKind{TrackVideo}, Segments: segs})
	if len(res.Missing) != 1 {
		t.Fatalf("missing=%v", res.Missing)
	}
	m := res.Missing[0]
	if m.Interval.Start != 4*s || m.Interval.End != 6*s {
		t.Fatalf("gap=%v", m.Interval)
	}
	if res.Complete {
		t.Fatal("gap means incomplete")
	}
}

func TestMergeReportsFullyMissingTrack(t *testing.T) {
	segs := []TrackSegment{seg("p1", TrackVideo, "v1", 0, 10*s, "d1")}
	res := Merge(MergeInput{Program: "p1", Span: Interval{0, 10 * s}, Kinds: []TrackKind{TrackVideo, TrackSubtitle}, Segments: segs})
	if len(res.Missing) != 1 || res.Missing[0].Kind != TrackSubtitle {
		t.Fatalf("missing=%v", res.Missing)
	}
	if res.Missing[0].Interval != (Interval{0, 10 * s}) {
		t.Fatalf("missing interval=%v", res.Missing[0].Interval)
	}
}

func TestMergeSameIntervalDigestConflict(t *testing.T) {
	segs := []TrackSegment{
		seg("p1", TrackVideo, "v1", 0, 10*s, "d1"),
		seg("p1", TrackVideo, "v2", 0, 10*s, "d2"),
	}
	res := Merge(MergeInput{Program: "p1", Span: Interval{0, 10 * s}, Kinds: []TrackKind{TrackVideo}, Segments: segs})
	if len(res.Conflicts) != 1 {
		t.Fatalf("conflicts=%v", res.Conflicts)
	}
	c := res.Conflicts[0]
	if c.Resolved || c.DigestA == c.DigestB {
		t.Fatalf("conflict should be unresolved: %+v", c)
	}
	if res.Complete {
		t.Fatal("unresolved conflict means incomplete")
	}
	if sel := res.Selections; len(sel) != 0 {
		t.Fatalf("no selection may be made without a rule: %v", sel)
	}
}

func TestMergeSameIntervalSameDigestAgrees(t *testing.T) {
	segs := []TrackSegment{
		seg("p1", TrackVideo, "v1", 0, 10*s, "same"),
		seg("p1", TrackVideo, "v2", 0, 10*s, "same"),
	}
	res := Merge(MergeInput{Program: "p1", Span: Interval{0, 10 * s}, Kinds: []TrackKind{TrackVideo}, Segments: segs})
	if len(res.Conflicts) != 0 || !res.Complete {
		t.Fatalf("conflicts=%v missing=%v", res.Conflicts, res.Missing)
	}
	if len(res.Selections) != 1 {
		t.Fatalf("selections=%v", res.Selections)
	}
	// Deterministic tie-break: lexical version id.
	if res.Selections[0].VersionID != "v1" {
		t.Fatalf("picked %s", res.Selections[0].VersionID)
	}
}

func TestMergePriorityResolvesConflict(t *testing.T) {
	segs := []TrackSegment{
		seg("p1", TrackVideo, "v1", 0, 10*s, "d1"),
		seg("p1", TrackVideo, "v2", 0, 10*s, "d2"),
	}
	rules := RuleSet{Rules: []PriorityRule{
		{Program: "p1", Kind: TrackVideo, VersionID: "v2", Priority: 10, Reason: "restored master"},
	}}
	res := Merge(MergeInput{Program: "p1", Span: Interval{0, 10 * s}, Kinds: []TrackKind{TrackVideo}, Segments: segs, Rules: rules})
	if len(res.Conflicts) != 1 {
		t.Fatalf("conflicts=%v", res.Conflicts)
	}
	c := res.Conflicts[0]
	if !c.Resolved || c.Chosen != "v2" {
		t.Fatalf("conflict=%+v", c)
	}
	if len(res.Selections) != 1 || res.Selections[0].VersionID != "v2" || res.Selections[0].Source != "priority" {
		t.Fatalf("selections=%v", res.Selections)
	}
	if !res.Complete {
		t.Fatal("resolved conflict should complete")
	}
}

func TestMergePriorityTieIsUnresolved(t *testing.T) {
	segs := []TrackSegment{
		seg("p1", TrackVideo, "v1", 0, 10*s, "d1"),
		seg("p1", TrackVideo, "v2", 0, 10*s, "d2"),
	}
	rules := RuleSet{Rules: []PriorityRule{
		{Program: "p1", Kind: TrackVideo, VersionID: "v1", Priority: 5},
		{Program: "p1", Kind: TrackVideo, VersionID: "v2", Priority: 5},
	}}
	res := Merge(MergeInput{Program: "p1", Span: Interval{0, 10 * s}, Kinds: []TrackKind{TrackVideo}, Segments: segs, Rules: rules})
	if len(res.Conflicts) != 1 || res.Conflicts[0].Resolved {
		t.Fatalf("tie must stay unresolved: %+v", res.Conflicts)
	}
}

func TestMergeRuleScopedToKind(t *testing.T) {
	segs := []TrackSegment{
		seg("p1", TrackVideo, "v1", 0, 10*s, "d1"),
		seg("p1", TrackVideo, "v2", 0, 10*s, "d2"),
	}
	// Rule names the subtitle track; it must not resolve the video conflict.
	rules := RuleSet{Rules: []PriorityRule{
		{Program: "p1", Kind: TrackSubtitle, VersionID: "v1", Priority: 99},
	}}
	res := Merge(MergeInput{Program: "p1", Span: Interval{0, 10 * s}, Kinds: []TrackKind{TrackVideo}, Segments: segs, Rules: rules})
	if res.Conflicts[0].Resolved {
		t.Fatal("rule for another kind must not apply")
	}
}

func TestMergePartialOverlapConflictCell(t *testing.T) {
	segs := []TrackSegment{
		seg("p1", TrackVideo, "v1", 0, 8*s, "d1"),
		seg("p1", TrackVideo, "v2", 4*s, 10*s, "d2"),
	}
	res := Merge(MergeInput{Program: "p1", Span: Interval{0, 10 * s}, Kinds: []TrackKind{TrackVideo}, Segments: segs})
	if len(res.Conflicts) != 1 {
		t.Fatalf("conflicts=%v", res.Conflicts)
	}
	c := res.Conflicts[0]
	if c.Interval != (Interval{4 * s, 8 * s}) {
		t.Fatalf("conflict interval=%v", c.Interval)
	}
	if len(res.Selections) != 2 {
		t.Fatalf("non-overlapping remainder should be selected: %v", res.Selections)
	}
}

func TestMergeCoalescesAgreeingAdjacentCells(t *testing.T) {
	segs := []TrackSegment{
		seg("p1", TrackVideo, "v1", 0, 5*s, "d"),
		seg("p1", TrackVideo, "v2", 5*s, 10*s, "d"),
	}
	res := Merge(MergeInput{Program: "p1", Span: Interval{0, 10 * s}, Kinds: []TrackKind{TrackVideo}, Segments: segs})
	// Different versions cannot coalesce, but the result must be deterministic.
	if len(res.Selections) != 2 {
		t.Fatalf("selections=%v", res.Selections)
	}
}

func TestMergeClipsSegmentsOutsideSpan(t *testing.T) {
	segs := []TrackSegment{
		seg("p1", TrackVideo, "v1", 0, 20*s, "d1"),
	}
	res := Merge(MergeInput{Program: "p1", Span: Interval{5 * s, 10 * s}, Kinds: []TrackKind{TrackVideo}, Segments: segs})
	if len(res.Missing) != 0 {
		t.Fatalf("missing=%v", res.Missing)
	}
	if len(res.Selections) != 1 || res.Selections[0].Interval != (Interval{5 * s, 10 * s}) {
		t.Fatalf("selections=%v", res.Selections)
	}
}

func TestMapProgramsDeterministic(t *testing.T) {
	segs := []TrackSegment{
		seg("p2", TrackVideo, "v2", 0, 10*s, "d2"),
		seg("p1", TrackVideo, "v1", 0, 10*s, "d1"),
	}
	spans := map[ProgramKey]Interval{"p1": {0, 10 * s}, "p2": {0, 10 * s}}
	res := MapPrograms([]ProgramKey{"p2", "p1"}, spans, []TrackKind{TrackVideo}, segs, RuleSet{})
	if len(res) != 2 || res[0].Program != "p1" || res[1].Program != "p2" {
		t.Fatalf("order=%v", res)
	}
}
