package report

import (
	"path/filepath"
	"testing"

	"rtrepair/internal/batch"
	"rtrepair/internal/clock"
	merrors "rtrepair/internal/errors"
	"rtrepair/internal/index"
	"rtrepair/internal/model"
	"rtrepair/internal/mp4"
)

func makeBuild(entries []model.TimelineEntry, keyframeOrders map[int]bool, scan *mp4.Scan) *batch.BuildResult {
	for i := range entries {
		if keyframeOrders[i] {
			entries[i].Keyframe = true
			entries[i].MP4MoofOffset = int64(100 + i)
		} else if entries[i].MP4MoofOffset == 0 {
			entries[i].MP4MoofOffset = int64(100 + i)
		}
	}
	return &batch.BuildResult{Entries: entries, Scan: scan}
}

func TestMetricsPerfectRates(t *testing.T) {
	entries := make([]model.TimelineEntry, 6)
	for i := range entries {
		entries[i] = model.TimelineEntry{
			OrderIndex: i, ExtendedSeq: uint64(i), RTPTimestamp: uint32(i) * 960,
			Source: "a", ClockRate: 48000,
			PlayStart: clock.New(int64(i)*20, 1000), PlayDuration: clock.New(20, 1000),
		}
	}
	// Trace declares keyframes at orders 0,2,4 and the index marks the same.
	scan := &mp4.Scan{Fragments: []mp4.Fragment{
		{TrackID: 1, Sequence: 1, Samples: 6, KeyframeSamples: []int{0, 2, 4}},
	}}
	b := makeBuild(entries, map[int]bool{0: true, 2: true, 4: true}, scan)

	dir := t.TempDir()
	store, err := index.Create(filepath.Join(dir, "i.bin"), 3)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(entries); i += 3 {
		end := i + 3
		if end > len(entries) {
			end = len(entries)
		}
		chunk := make([]index.Entry, 0, end-i)
		for _, e := range entries[i:end] {
			chunk = append(chunk, index.Entry{
				OrderIndex: uint32(e.OrderIndex), ExtendedSeq: e.ExtendedSeq,
				RTPTimestamp: e.RTPTimestamp, Source: e.Source, ClockRate: e.ClockRate,
				PlayStartNum: e.PlayStart.Num(), PlayStartDen: e.PlayStart.Den(),
				PlayDurNum: e.PlayDuration.Num(), PlayDurDen: e.PlayDuration.Den(),
				MP4MoofOffset: e.MP4MoofOffset, Keyframe: e.Keyframe,
			})
		}
		if _, err := store.WriteChunk(chunk); err != nil {
			t.Fatal(err)
		}
	}
	defer store.Close()

	m, err := FromBuildAndStore(b, store, 0)
	if err != nil {
		t.Fatal(err)
	}
	if m.RoundTrip != 1.0 {
		t.Fatalf("roundtrip = %.3f want 1.000", m.RoundTrip)
	}
	if m.KeyframeHit != 1.0 || m.KeyframesTotal != 3 || m.KeyframesHit != 3 {
		t.Fatalf("keyframe hit = %.3f (%d/%d)", m.KeyframeHit, m.KeyframesHit, m.KeyframesTotal)
	}
	if len(m.ChunkHashes) != 2 || m.ContentHash == "" {
		t.Fatal("hashes missing")
	}
	if m.TimelineSeconds <= 0 {
		t.Fatalf("timeline seconds = %f", m.TimelineSeconds)
	}
}

func TestMetricsBoundaryAndProblemCounts(t *testing.T) {
	entries := []model.TimelineEntry{{OrderIndex: 0, PlayStart: clock.Zero(), PlayDuration: clock.New(20, 1000)}}
	scan := &mp4.Scan{
		Fragments: []mp4.Fragment{{TrackID: 1, Sequence: 1, Samples: 1, KeyframeSamples: []int{0}}},
		Problems:  []*merrors.Error{merrors.New(merrors.StageMP4, merrors.ReasonInvalidSample, "t", 9, "x")},
	}
	b := &batch.BuildResult{
		Entries: entries,
		Scan:    scan,
		Stats: batch.PipelineStats{
			Gaps: 2, Duplicates: 3, Late: 1, Wraps: 1,
			IngestErrors: []*merrors.Error{{Reason: merrors.ReasonMalformedLine}},
		},
		Boundaries: []model.Boundary{
			{Kind: merrors.ReasonSourceSwitch, Offset: 5},
			{Kind: merrors.ReasonClockRewind, Offset: 7},
		},
	}
	m, err := FromBuildAndStore(b, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if m.Gaps != 2 || m.Duplicates != 3 || m.Late != 1 || m.Wraps != 1 {
		t.Fatalf("counters wrong: %+v", m)
	}
	if m.SourceSwitches != 1 || m.ClockRewinds != 1 || m.MP4Problems != 1 || m.IngestErrors != 1 {
		t.Fatalf("boundary/problem counts wrong: %+v", m)
	}
	if m.RoundTrip != 0 || m.KeyframeHit != 0 {
		t.Fatal("rates without a store must stay zero")
	}
	if hashes := FragmentHashes(scan); len(hashes) != 1 || hashes[0] == "" {
		t.Fatalf("fragment hashes = %v", hashes)
	}
}
