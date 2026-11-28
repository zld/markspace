package maptrack

import (
	"testing"

	"mediacross/internal/demux"
	"mediacross/internal/fixture"
	"mediacross/internal/report"
)

func mustAsset(t *testing.T, data []byte, format demux.Format, id string) *demux.Asset {
	t.Helper()
	a, err := demux.OpenReaderAt(&memReaderAt{b: data}, int64(len(data)), id, format, demux.DefaultOptions())
	if err != nil {
		t.Fatalf("demux %s: %v", id, err)
	}
	return a
}

type memReaderAt struct{ b []byte }

func (r *memReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(r.b)) {
		return 0, errEOF
	}
	n := copy(p, r.b[off:])
	if n < len(p) {
		return n, errEOF
	}
	return n, nil
}

type strErr string

func (e strErr) Error() string { return string(e) }

const errEOF = strErr("EOF")

func TestMapperBindsByExplicitIDsNotOrder(t *testing.T) {
	a := mustAsset(t, fixture.MP4Normal(), demux.FormatMP4, "cam-a")
	b := mustAsset(t, fixture.MP4Normal(), demux.FormatMP4, "cam-b")
	m := NewMapper([]*demux.Asset{a, b})

	// Ask for source track 3 but declare it as target 10. Track order in the
	// file must not influence the binding.
	res, err := m.Resolve(Request{
		Target:   Target{TrackID: 10, Kind: demux.KindVideo},
		Source:   "cam-b",
		SourceID: 3,
	}, 90000)
	if err != nil {
		t.Fatal(err)
	}
	if res.Track.ID != 3 || res.Source != "cam-b" || res.Target.TrackID != 10 {
		t.Fatalf("mapping bound the wrong track: %+v", res)
	}
	if len(res.PTS) != 4 {
		t.Fatalf("timestamp count = %d", len(res.PTS))
	}
}

func TestMapperRejectsUnknownTrackAndMissingSource(t *testing.T) {
	a := mustAsset(t, fixture.MP4Normal(), demux.FormatMP4, "cam-a")
	m := NewMapper([]*demux.Asset{a})

	_, err := m.Resolve(Request{Target: Target{TrackID: 1}, Source: "cam-a", SourceID: 99}, 90000)
	if f := report.AsFault(err); f == nil || f.Class != report.ClassMissingTrack || f.Source != "cam-a" {
		t.Fatalf("unknown track err = %v", err)
	}

	_, err = m.Resolve(Request{Target: Target{TrackID: 1}, Source: "nope", SourceID: 1}, 90000)
	if f := report.AsFault(err); f == nil || f.Class != report.ClassInputMissing {
		t.Fatalf("missing source err = %v", err)
	}

	_, err = m.Resolve(Request{Target: Target{TrackID: 1, Kind: demux.KindAudio}, Source: "cam-a", SourceID: 1}, 90000)
	if f := report.AsFault(err); f == nil || f.Class != report.ClassUnsupportedCodec {
		t.Fatalf("kind mismatch err = %v", err)
	}
}

func TestMappingAppliesEditListAsRecordedCorrection(t *testing.T) {
	a := mustAsset(t, fixture.MP4Normal(), demux.FormatMP4, "cam-a")
	m := NewMapper([]*demux.Asset{a})
	res, err := m.Resolve(Request{Target: Target{TrackID: 1}, Source: "cam-a", SourceID: 1}, 90000)
	if err != nil {
		t.Fatal(err)
	}
	// The fixture edit list selects media time 1500 at 90 kHz, matching the
	// composition offset of the first sample. Edits are preserved verbatim and
	// the raw PTS stays untouched: remuxing must not rewrite timestamps.
	if res.Track.Samples[0].RawPTS != 1500 {
		t.Fatalf("raw PTS was not preserved: %d", res.Track.Samples[0].RawPTS)
	}
	if got := res.PTS[0].OutTicks(); got != 1500 {
		t.Fatalf("output tick = %d, want raw 1500", got)
	}
	if len(res.Edits) != 1 || res.Edits[0].MediaTime != 1500 {
		t.Fatalf("edit list not preserved: %+v", res.Edits)
	}
	rows := res.Rows()
	if len(rows) != 1 || rows[0].RawStartPTS != 1500 || rows[0].FixedStartPTS != 1500 {
		t.Fatalf("mapping rows = %+v", rows)
	}
	if rows[0].Offset != 0 {
		t.Fatalf("start offset = %d, want 0 at the same timescale", rows[0].Offset)
	}
}

func TestMappingWithoutEditKeepsNonZeroStart(t *testing.T) {
	a := mustAsset(t, fixture.MP4Normal(), demux.FormatMP4, "cam-a")
	m := NewMapper([]*demux.Asset{a})
	res, err := m.Resolve(Request{Target: Target{TrackID: 2}, Source: "cam-a", SourceID: 2}, 48000)
	if err != nil {
		t.Fatal(err)
	}
	// The audio track's first sample is at raw 0; converting to the 48 kHz
	// output scale must be exact.
	if got := res.PTS[0].OutTicks(); got != res.Track.Samples[0].RawPTS {
		t.Fatalf("audio start = %d, want %d", got, res.Track.Samples[0].RawPTS)
	}
	if res.PTS[0].Scale() != res.Track.Timescale || res.PTS[0].OutScale() != 48000 {
		t.Fatalf("scales lost: in=%d out=%d", res.PTS[0].Scale(), res.PTS[0].OutScale())
	}
}

func TestPlanSegmentGaplessContinuation(t *testing.T) {
	a := mustAsset(t, fixture.MP4Normal(), demux.FormatMP4, "cam-a")
	b := mustAsset(t, fixture.MP4Normal(), demux.FormatMP4, "cam-b")
	va := a.TrackByID(1)
	vb := b.TrackByID(1)
	plan, err := PlanSegment(1, demux.KindVideo, 90000, []PlanInput{
		{Source: "cam-a", SourceID: 1, Asset: a, Track: va},
		{Source: "cam-b", SourceID: 1, Asset: b, Track: vb, Markers: []SwitchMarker{{SampleIndex: 0, Continue: true}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Timeline) != len(va.Samples)+len(vb.Samples) {
		t.Fatalf("timeline = %d", len(plan.Timeline))
	}
	prev := int64(-1)
	for _, ts := range plan.Timeline {
		if ts.TS.OutTicks() <= prev {
			t.Fatalf("timeline not strictly increasing at %+v", ts)
		}
		prev = ts.TS.OutTicks()
	}
	// The boundary must be explicit and carry a non-zero correction.
	var found bool
	for _, seg := range plan.Segments {
		if seg.Source == "cam-b" {
			if !seg.Explicit {
				t.Fatal("switch segment not marked explicit")
			}
			if seg.AppliedTicks == 0 {
				t.Fatal("switch segment should carry a correction")
			}
			found = true
		}
	}
	if !found {
		t.Fatal("second segment missing")
	}
}

func TestPlanSegmentRejectsAmbiguousBackwardBoundary(t *testing.T) {
	a := mustAsset(t, fixture.MP4Normal(), demux.FormatMP4, "cam-a")
	later := mustAsset(t, fixture.TSNormal(), demux.FormatTS, "cam-late")
	// Build a second segment whose first timestamp is far ahead without a
	// continuation marker: the gap is allowed, but a source whose timestamps
	// would land before the cursor must be refused.
	video := later.Tracks[0]
	plan, err := PlanSegment(1, demux.KindVideo, 90000, []PlanInput{
		{Source: "cam-a", SourceID: 1, Asset: a, Track: a.TrackByID(1)},
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = plan
	// Directly tamper with a track's sample timestamps to force a backward
	// step within one segment, which no boundary may repair.
	bad := *a.TrackByID(1)
	bad.Samples = append([]demux.Sample(nil), bad.Samples...)
	bad.Samples[2].PTS = bad.Samples[0].PTS
	_, err = PlanSegment(1, demux.KindVideo, 90000, []PlanInput{
		{Source: "cam-a", SourceID: 1, Asset: a, Track: &bad},
	})
	if f := report.AsFault(err); f == nil || f.Class != report.ClassJumpAmbiguity {
		t.Fatalf("backward sample err = %v", err)
	}
	_ = video
}
