package index

import (
	"bytes"
	"testing"

	"mediakernel/internal/clock"
	"mediakernel/internal/fault"
	"mediakernel/internal/mp4scan"
	"mediakernel/internal/synth"
)

func buildIndex(t *testing.T) *Index {
	t.Helper()
	spec := synth.TrackSpec{
		ID: 1, Handler: [4]byte{'v', 'i', 'd', 'e'}, Timescale: 90000,
		Samples: []synth.SampleSpec{
			{Delta: 3000, Body: []byte("s0")},
			{Delta: 3000, Body: []byte("s1")},
			{Delta: 3000, Body: []byte("s2")},
			{Delta: 3000, Body: []byte("s3")},
		},
		Keyframes: []uint32{1},
	}
	mp4Bytes, err := synth.BuildMP4([]synth.TrackSpec{spec})
	if err != nil {
		t.Fatal(err)
	}
	c, err := mp4scan.Scan(bytes.NewReader(mp4Bytes))
	if err != nil {
		t.Fatal(err)
	}
	idx, err := Build(c)
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func TestBuildAndCounts(t *testing.T) {
	idx := buildIndex(t)
	if idx.TrackCount() != 1 || idx.EntryCount() != 4 {
		t.Fatalf("counts = %d tracks %d entries", idx.TrackCount(), idx.EntryCount())
	}
	entries, _ := idx.Entries(1)
	for i, e := range entries {
		if e.DTSStart != uint64(i*3000) || e.DTSEnd != uint64((i+1)*3000) {
			t.Fatalf("entry %d ticks wrong: %+v", i, e)
		}
		if i == 0 && !e.Keyframe {
			t.Fatal("first sample should be keyframe")
		}
	}
}

func TestFindAt(t *testing.T) {
	idx := buildIndex(t)
	for _, tick := range []uint64{0, 2999} {
		e, err := idx.FindAt(1, tick)
		if err != nil || e.SampleNo != 1 {
			t.Fatalf("tick %d -> %+v, %v", tick, e, err)
		}
	}
	e, err := idx.FindAt(1, 3000)
	if err != nil || e.SampleNo != 2 {
		t.Fatalf("tick 3000 -> %+v, %v", e, err)
	}
	// Tick at/after the final sample end: no match.
	if _, err := idx.FindAt(1, 12000); fault.AsError(err).Code != fault.CodeEmptyRange {
		t.Fatalf("want empty range, got %v", err)
	}
}

func TestUnknownTrack(t *testing.T) {
	idx := buildIndex(t)
	if _, err := idx.Entries(99); fault.AsError(err).Code != fault.CodeNoSuchTrack {
		t.Fatalf("want no-such-track, got %v", err)
	}
}

func TestTickSecondConversion(t *testing.T) {
	idx := buildIndex(t)
	sec, err := idx.TicksToSeconds(1, 45000)
	if err != nil || sec.String() != "1/2" {
		t.Fatalf("ticks->seconds = %s, %v", sec, err)
	}
	ticks, err := idx.SecondsToTicks(1, sec)
	if err != nil || ticks != 45000 {
		t.Fatalf("seconds->ticks = %d, %v", ticks, err)
	}
	// 1/7 of a second does not land on an integer 90k tick (90000 % 7 != 0).
	seventh, _ := clock.NewRat(1, 7)
	_, err = idx.SecondsToTicks(1, seventh)
	fe := fault.AsError(err)
	if fe == nil || fe.Code != fault.CodeUnrepresentable {
		t.Fatalf("want unrepresentable, got %v", err)
	}
}

func TestMultiTrackOrdering(t *testing.T) {
	v := synth.TrackSpec{ID: 7, Handler: [4]byte{'v'}, Timescale: 1000,
		Samples: []synth.SampleSpec{{Delta: 10, Body: []byte("v")}}}
	a := synth.TrackSpec{ID: 2, Handler: [4]byte{'s'}, Timescale: 8000,
		Samples: []synth.SampleSpec{{Delta: 20, Body: []byte("a")}}}
	mp4Bytes, _ := synth.BuildMP4([]synth.TrackSpec{v, a})
	c, _ := mp4scan.Scan(bytes.NewReader(mp4Bytes))
	idx, err := Build(c)
	if err != nil {
		t.Fatal(err)
	}
	if got := idx.OrderedTracks(); got[0] != 2 || got[1] != 7 {
		t.Fatalf("track order = %v, want [2 7]", got)
	}
}
