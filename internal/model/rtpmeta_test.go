package model_test

import (
	"testing"

	"mediakernel/internal/fixture"
	"mediakernel/internal/model"
)

func remuxResultForRTP(t *testing.T) ([]model.MappedTrack, *model.RemuxResult) {
	t.Helper()
	paths := generateFixtures(t)
	tracks, _, err := model.Demux(paths[fixture.GoodFile])
	if err != nil {
		t.Fatal(err)
	}
	spec, _ := model.LoadMapping(paths[fixture.MapFile])
	mapped, err := model.ValidateMapping(spec, tracks)
	if err != nil {
		t.Fatal(err)
	}
	res, err := model.Remux(paths[fixture.GoodFile], mapped, spec,
		joinTemp(t, "r.mov"))
	if err != nil {
		t.Fatal(err)
	}
	return mapped, res
}

func TestBuildRTPRecords(t *testing.T) {
	mapped, res := remuxResultForRTP(t)
	cfg := model.RTPConfig{SSRC: 0xDEADBEEF, PayloadType: 96, ClockRate: 90000}
	records, err := model.BuildRTPRecords(mapped, res, cfg)
	if err != nil {
		t.Fatalf("build records: %+v", err)
	}
	if len(records) != 8 {
		t.Fatalf("want 8 RTP records, got %d", len(records))
	}
	// contiguous per-track sequence numbers starting at zero
	counts := map[uint32]int{}
	for _, r := range records {
		if r.SSRC != cfg.SSRC || r.PayloadType != 96 {
			t.Fatalf("record header fields wrong: %+v", r)
		}
		if r.Sequence != uint16(counts[r.SourceTrackID]) {
			t.Fatalf("non-contiguous sequence on track %d: %+v", r.SourceTrackID, r)
		}
		counts[r.SourceTrackID]++
	}
	if counts[1] != 4 || counts[2] != 4 {
		t.Fatalf("per-track record counts wrong: %v", counts)
	}
	// timestamps track the target DTS; first record starts at zero
	if records[0].Timestamp != 0 {
		t.Fatalf("first RTP timestamp must be 0, got %d", records[0].Timestamp)
	}
	// marker bit mirrors sync samples (video sample 0 and 3)
	markers := []bool{}
	for _, r := range records {
		if r.SourceTrackID == 1 {
			markers = append(markers, r.Marker)
		}
	}
	wantMarkers := []bool{true, false, false, true}
	for i := range wantMarkers {
		if markers[i] != wantMarkers[i] {
			t.Fatalf("marker mismatch at %d: %v", i, markers)
		}
	}
}

func TestBuildRTPRecordsRejectsZeroClock(t *testing.T) {
	mapped, res := remuxResultForRTP(t)
	if _, err := model.BuildRTPRecords(mapped, res, model.RTPConfig{ClockRate: 0}); err == nil ||
		model.AsFault(err).Code != model.CodeTimescaleOverflow {
		t.Fatalf("want timescale overflow, got %v", err)
	}
}

func TestRTPRecordsJSON(t *testing.T) {
	mapped, res := remuxResultForRTP(t)
	recs, err := model.BuildRTPRecords(mapped, res,
		model.RTPConfig{SSRC: 1, PayloadType: 97, ClockRate: 90000})
	if err != nil {
		t.Fatal(err)
	}
	b1, err := model.RTPRecordsJSON(recs)
	if err != nil || len(b1) == 0 {
		t.Fatalf("json render: %v", err)
	}
	b2, _ := model.RTPRecordsJSON(recs)
	if string(b1) != string(b2) {
		t.Fatal("RTP JSON must be deterministic")
	}
}
