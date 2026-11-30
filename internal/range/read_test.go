package rng

import (
	"bytes"
	"testing"

	"mediakernel/internal/fault"
	"mediakernel/internal/index"
	"mediakernel/internal/mp4scan"
	"mediakernel/internal/synth"
)

func fixture(t *testing.T) (*index.Index, []byte) {
	t.Helper()
	spec := synth.TrackSpec{
		ID: 3, Handler: [4]byte{'v', 'i', 'd', 'e'}, Timescale: 1000,
		Samples: []synth.SampleSpec{
			{Delta: 100, Body: []byte("aaaa")},     // [0,100)
			{Delta: 100, Body: []byte("bbbbbb")},   // [100,200)
			{Delta: 100, Body: []byte("cc")},       // [200,300)
			{Delta: 100, Body: []byte("dddddddd")}, // [300,400)
		},
	}
	mp4Bytes, err := synth.BuildMP4([]synth.TrackSpec{spec})
	if err != nil {
		t.Fatal(err)
	}
	c, err := mp4scan.Scan(bytes.NewReader(mp4Bytes))
	if err != nil {
		t.Fatal(err)
	}
	idx, err := index.Build(c)
	if err != nil {
		t.Fatal(err)
	}
	return idx, mp4Bytes
}

func TestReadHalfOpenBoundaries(t *testing.T) {
	idx, _ := fixture(t)
	// Window [100,300): samples 2 and 3, excludes sample touching start (1)
	// and the one starting exactly at end (4 starts at 300).
	res, err := Read(idx, Bounds{TrackID: 3, Start: 100, End: 300})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Samples) != 2 {
		t.Fatalf("matched %d samples, want 2", len(res.Samples))
	}
	if res.Samples[0].Entry.SampleNo != 2 || res.Samples[1].Entry.SampleNo != 3 {
		t.Fatalf("sample numbers = %d,%d", res.Samples[0].Entry.SampleNo,
			res.Samples[1].Entry.SampleNo)
	}
}

func TestReadPointBoundaries(t *testing.T) {
	idx, _ := fixture(t)
	// A window ending exactly at a sample start excludes that sample.
	res, err := Read(idx, Bounds{TrackID: 3, Start: 0, End: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Samples) != 1 || res.Samples[0].Entry.SampleNo != 1 {
		t.Fatalf("want only sample 1, got %+v", res.Samples)
	}
	// Window starting exactly at a sample start includes it.
	res, err = Read(idx, Bounds{TrackID: 3, Start: 300, End: 400})
	if err != nil || len(res.Samples) != 1 || res.Samples[0].Entry.SampleNo != 4 {
		t.Fatalf("want only sample 4, got %v %v", res, err)
	}
}

func TestReadSourceOffsetsAndBytes(t *testing.T) {
	idx, raw := fixture(t)
	res, err := Read(idx, Bounds{TrackID: 3, Start: 0, End: 100})
	if err != nil {
		t.Fatal(err)
	}
	m := res.Samples[0]
	got, err := SampleBytes(bytes.NewReader(raw), m)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "aaaa" {
		t.Fatalf("source bytes = %q", got)
	}
	if m.SourceFrom != m.Entry.FileOffset || m.SourceTo-m.SourceFrom != uint64(m.Entry.Size) {
		t.Fatalf("source span wrong: %+v", m)
	}
}

func TestEmptyAndInvertedRange(t *testing.T) {
	idx, _ := fixture(t)
	if _, err := Read(idx, Bounds{TrackID: 3, Start: 100, End: 100}); fault.AsError(err).Code != fault.CodeEmptyRange {
		t.Fatalf("want empty range, got %v", err)
	}
	if _, err := Read(idx, Bounds{TrackID: 3, Start: 200, End: 50}); fault.AsError(err).Code != fault.CodeEmptyRange {
		t.Fatalf("want empty range for inverted, got %v", err)
	}
	// Valid window outside every sample.
	if _, err := Read(idx, Bounds{TrackID: 3, Start: 900, End: 1000}); fault.AsError(err).Code != fault.CodeEmptyRange {
		t.Fatalf("want empty range beyond tail, got %v", err)
	}
}

func TestDuplicateTrackRequest(t *testing.T) {
	idx, _ := fixture(t)
	_, err := ReadMulti(idx, []Bounds{
		{TrackID: 3, Start: 0, End: 100},
		{TrackID: 3, Start: 100, End: 200},
	})
	if fault.AsError(err).Code != fault.CodeDuplicateTrack {
		t.Fatalf("want duplicate track fault, got %v", err)
	}
}

func TestReadMultiDistinctTracks(t *testing.T) {
	v := synth.TrackSpec{ID: 1, Handler: [4]byte{'v'}, Timescale: 1000,
		Samples: []synth.SampleSpec{{Delta: 100, Body: []byte("v")}}}
	a := synth.TrackSpec{ID: 2, Handler: [4]byte{'s'}, Timescale: 8000,
		Samples: []synth.SampleSpec{{Delta: 200, Body: []byte("a")}}}
	mp4Bytes, _ := synth.BuildMP4([]synth.TrackSpec{v, a})
	c, _ := mp4scan.Scan(bytes.NewReader(mp4Bytes))
	idx, _ := index.Build(c)
	res, err := ReadMulti(idx, []Bounds{
		{TrackID: 1, Start: 0, End: 100},
		{TrackID: 2, Start: 0, End: 200},
	})
	if err != nil || len(res) != 2 {
		t.Fatalf("multi read = %d, %v", len(res), err)
	}
}
