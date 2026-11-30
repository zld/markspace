package archive

import "testing"

func TestEntriesMergeAcrossTracks(t *testing.T) {
	// Two tracks damaged over the same span collapse into one entry that
	// keeps both track numbers and both source offsets.
	media := []AnomalyError{
		{Code: CodeChecksumMismatch, Stage: StageValidate, Part: "media", Track: 1,
			Offset: 100, Interval: Interval{Start: 0, End: 80_000_000}, Source: "cluster-crc"},
		{Code: CodeChecksumMismatch, Stage: StageValidate, Part: "media", Track: 2,
			Offset: 140, Interval: Interval{Start: 0, End: 80_000_000}, Source: "cluster-crc"},
	}
	entries := BuildEntries(media, nil, nil, nil, nil, nil)
	if len(entries) != 1 {
		t.Fatalf("expected one merged entry, got %d: %+v", len(entries), entries)
	}
	e := entries[0]
	if len(e.Tracks) != 2 || e.Tracks[0] != 1 || e.Tracks[1] != 2 {
		t.Fatalf("tracks=%v", e.Tracks)
	}
	if len(e.Offsets) != 2 || e.Offsets[0] != 100 || e.Offsets[1] != 140 {
		t.Fatalf("offsets=%v", e.Offsets)
	}
	if e.Conclusion != ConclusionFailed {
		t.Fatalf("conclusion=%s", e.Conclusion)
	}
}

func TestEntriesKeepAdjacentIntervalsSeparate(t *testing.T) {
	media := []AnomalyError{
		{Code: CodeRTPMissingBurst, Stage: StageScan, Part: "rtp", Offset: -1, Interval: Interval{Start: 0, End: 40}},
		{Code: CodeRTPMissingBurst, Stage: StageScan, Part: "rtp", Offset: -1, Interval: Interval{Start: 40, End: 80}},
	}
	entries := BuildEntries(nil, media, nil, nil, nil, nil)
	if len(entries) != 2 {
		t.Fatalf("touching intervals must stay separate, got %d", len(entries))
	}
}

func TestEntriesSortedDeterministically(t *testing.T) {
	media := []AnomalyError{
		{Code: CodeBadVINT, Stage: StageScan, Part: "media", Offset: 50, Interval: Interval{Start: 500, End: 600}},
		{Code: CodeTruncatedBlock, Stage: StageScan, Part: "media", Offset: 10, Interval: Interval{Start: 0, End: 100}},
	}
	a := BuildEntries(media, nil, nil, nil, nil, nil)
	b := BuildEntries(media, nil, nil, nil, nil, nil)
	if len(a) != len(b) {
		t.Fatal("entry count differs")
	}
	for i := range a {
		if a[i].Interval != b[i].Interval {
			t.Fatalf("ordering differs at %d", i)
		}
	}
	if a[0].Interval.Start > a[1].Interval.Start {
		t.Fatal("entries not sorted by start")
	}
}
