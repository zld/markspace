package merge

import (
	"testing"

	"continuity/internal/clock"
	"continuity/internal/fault"
)

func rat(t *testing.T, num, den int64) *clock.Rat {
	t.Helper()
	r, err := clock.New(num, den)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// durs builds n equal sample durations.
func durs(t *testing.T, n int, num, den int64) []*clock.Rat {
	out := make([]*clock.Rat, n)
	for i := range out {
		out[i] = rat(t, num, den)
	}
	return out
}

func TestDeterministicOrdering(t *testing.T) {
	// Same set built in two insertion orders must yield identical output.
	mk := func() []Segment {
		return []Segment{
			{ID: "b", Anchor: rat(t, 2, 1), Track: 1, SampleDurations: durs(t, 2, 1, 1)},
			{ID: "a", Anchor: rat(t, 0, 1), Track: 1, SampleDurations: durs(t, 2, 1, 1)},
		}
	}
	m1, err := Build(OverlapCrop, mk())
	if err != nil {
		t.Fatal(err)
	}
	rev := []Segment{mk()[1], mk()[0]}
	m2, err := Build(OverlapCrop, rev)
	if err != nil {
		t.Fatal(err)
	}
	if len(m1.Entries) != len(m2.Entries) {
		t.Fatal("entry count differs")
	}
	for i := range m1.Entries {
		if m1.Entries[i] != m2.Entries[i] {
			t.Fatalf("non-deterministic order at %d:\n%+v\n%+v", i, m1.Entries[i], m2.Entries[i])
		}
	}
	if m1.Entries[0].SegmentID != "a" {
		t.Fatal("earlier anchor must sort first")
	}
}

func TestGapRetainedAndMarked(t *testing.T) {
	segs := []Segment{
		{ID: "a", Anchor: rat(t, 0, 1), Track: 1, SampleDurations: durs(t, 1, 1, 1)},
		// Starts at 2s while previous ended at 1s -> 1s gap.
		{ID: "b", Anchor: rat(t, 2, 1), Track: 1, SampleDurations: durs(t, 1, 1, 1)},
	}
	m, err := Build(OverlapCrop, segs)
	if err != nil {
		t.Fatal(err)
	}
	var gaps int
	for _, e := range m.Entries {
		if e.Gap {
			gaps++
			if e.GapEnd-e.GapStart != clock.MasterTimescale {
				t.Fatalf("gap width wrong: %d", e.GapEnd-e.GapStart)
			}
		}
	}
	if gaps != 1 {
		t.Fatalf("want exactly 1 marked gap, got %d", gaps)
	}
}

func TestOverlapCropAdvancesNoRegression(t *testing.T) {
	// First segment occupies [0,2s); backup anchors at 1s (overlap).
	segs := []Segment{
		{ID: "main", Anchor: rat(t, 0, 1), Track: 1, SampleDurations: durs(t, 2, 1, 1)},
		{ID: "backup", Anchor: rat(t, 1, 1), Track: 1, SampleDurations: durs(t, 2, 1, 1)},
	}
	m, err := Build(OverlapCrop, segs)
	if err != nil {
		t.Fatal(err)
	}
	// Crop forces backup samples to begin no earlier than the cursor.
	var prev uint64
	for _, e := range m.Entries {
		if e.StartTicks < prev {
			t.Fatalf("time regression: %d after %d", e.StartTicks, prev)
		}
		prev = e.StartTicks
	}
	if err := verifyMonotonic(m); err != nil {
		t.Fatal(err)
	}
}

func TestMultiTrackIndependentCursors(t *testing.T) {
	segs := []Segment{
		{ID: "v", Anchor: rat(t, 0, 1), Track: 1, SampleDurations: durs(t, 1, 1, 1)},
		{ID: "a", Anchor: rat(t, 0, 1), Track: 2, SampleDurations: durs(t, 1, 1, 1)},
	}
	m, err := Build(OverlapCrop, segs)
	if err != nil {
		t.Fatal(err)
	}
	tracks := map[int]bool{}
	for _, e := range m.Entries {
		tracks[e.Track] = true
	}
	if !tracks[1] || !tracks[2] {
		t.Fatal("both tracks must be present")
	}
}

func TestZeroDurationSampleRejected(t *testing.T) {
	segs := []Segment{
		{ID: "a", Anchor: rat(t, 0, 1), Track: 1, SampleDurations: []*clock.Rat{rat(t, 0, 1)}},
	}
	_, err := Build(OverlapCrop, segs)
	if fault.CodeOf(err) != fault.CodeZeroDuration {
		t.Fatalf("want zero_duration, got %v", err)
	}
}

func TestBadPolicyRejected(t *testing.T) {
	_, err := Build("nonsense", nil)
	if fault.CodeOf(err) != fault.CodeArg {
		t.Fatalf("want invalid_argument, got %v", err)
	}
}

func TestManifestSummaryStable(t *testing.T) {
	segs := []Segment{
		{ID: "a", Anchor: rat(t, 0, 1), Track: 1, SampleDurations: durs(t, 3, 1, 1)},
	}
	m1, _ := Build(OverlapCrop, segs)
	m2, _ := Build(OverlapCrop, segs)
	if m1.DurationTicks != 3*clock.MasterTimescale || m1.DurationTicks != m2.DurationTicks {
		t.Fatal("duration summary unstable")
	}
}

func TestManifestSHA256Deterministic(t *testing.T) {
	segs := []Segment{
		{ID: "a", Anchor: rat(t, 0, 1), Track: 1, SampleDurations: durs(t, 2, 1, 1)},
		{ID: "b", Anchor: rat(t, 3, 1), Track: 1, SampleDurations: durs(t, 1, 1, 1)},
	}
	m1, err := Build(OverlapCrop, segs)
	if err != nil {
		t.Fatal(err)
	}
	m2, _ := Build(OverlapCrop, segs)
	h1, err := m1.SHA256()
	if err != nil {
		t.Fatal(err)
	}
	h2, _ := m2.SHA256()
	if h1 == "" || h1 != h2 {
		t.Fatalf("manifest hash must be stable and non-empty: %q %q", h1, h2)
	}
}
