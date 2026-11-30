package track

import (
	"testing"

	"media-check/internal/codec"
	"media-check/internal/container"
	"media-check/internal/fault"
)

func fileWith(sampleOffsets []int64, sizes []int32, stamps []uint64) *container.File {
	tr := container.Track{
		Offset: 100, TrackID: 1, Handler: "vide", Codec: codec.H264,
		SampleEntry: "avc1", Timescale: 30000, NALLength: 4,
	}
	for i := range sampleOffsets {
		tr.Samples = append(tr.Samples, container.Sample{
			Index: i, Offset: sampleOffsets[i], Size: sizes[i],
			Timestamp: stamps[i], Duration: 1000, Keyframe: i%2 == 0,
		})
	}
	return &container.File{MoovOffset: 32, Timescale: 1000, Tracks: []container.Track{tr}}
}

func standard() *container.File {
	return fileWith(
		[]int64{1000, 1100, 1250},
		[]int32{100, 150, 200},
		[]uint64{0, 1001, 2002},
	)
}

func TestValidateOK(t *testing.T) {
	f := standard()
	maps := []Mapping{
		{TrackID: 1, Sample: 0, Offset: 1000, Size: 100},
		{TrackID: 1, Sample: 2, Offset: 1250, Size: 200},
	}
	tl, err := Validate(f, []uint32{1}, maps, nil, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tl.Samples) != 3 {
		t.Fatalf("samples=%d", len(tl.Samples))
	}
	// 1001 ticks at 30000 -> floor(1001*90000/30000) = 3003 exactly.
	if tl.Samples[1].Timestamp != 3003 {
		t.Fatalf("ts=%d", tl.Samples[1].Timestamp)
	}
	if tl.MaxAlignError >= 1_000_000 {
		t.Fatalf("align error %d", tl.MaxAlignError)
	}
}

func TestRequiredTrackMissing(t *testing.T) {
	_, err := Validate(standard(), []uint32{1, 2}, nil, nil, Limits{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeTrackMissing {
		t.Fatalf("err=%v", err)
	}
	if fe.Offset != 32 {
		t.Fatalf("offset=%d", fe.Offset)
	}
}

func TestDuplicateMapping(t *testing.T) {
	maps := []Mapping{
		{TrackID: 1, Sample: 1, Offset: 1100, Size: 150},
		{TrackID: 1, Sample: 1, Offset: 1100, Size: 150},
	}
	_, err := Validate(standard(), nil, maps, nil, Limits{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeTrackDuplicate {
		t.Fatalf("err=%v", err)
	}
}

func TestMappingMismatch(t *testing.T) {
	maps := []Mapping{{TrackID: 1, Sample: 0, Offset: 999, Size: 100}}
	_, err := Validate(standard(), nil, maps, nil, Limits{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeTrackSliceOutOfRange || fe.Offset != 999 {
		t.Fatalf("err=%v", err)
	}
}

func TestMappingBadSample(t *testing.T) {
	maps := []Mapping{{TrackID: 1, Sample: 7, Offset: 1000, Size: 100}}
	_, err := Validate(standard(), nil, maps, nil, Limits{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeTrackSliceOutOfRange {
		t.Fatalf("err=%v", err)
	}
}

func TestMappingAbsentTrack(t *testing.T) {
	maps := []Mapping{{TrackID: 9, Sample: 0, Offset: 1000, Size: 100}}
	_, err := Validate(standard(), nil, maps, nil, Limits{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeTrackMissing {
		t.Fatalf("err=%v", err)
	}
}

func TestTimeRegression(t *testing.T) {
	f := fileWith([]int64{1000, 1100}, []int32{10, 10}, []uint64{50, 40})
	_, err := Validate(f, nil, nil, nil, Limits{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeTrackTimeRegression || fe.Offset != 1100 {
		t.Fatalf("err=%v", err)
	}
}

func TestSlicesInsideSample(t *testing.T) {
	// Slice fully inside sample 2.
	slices := []Slice{{TrackID: 1, Offset: 1300, Size: 100}}
	if _, err := Validate(standard(), nil, nil, slices, Limits{}); err != nil {
		t.Fatal(err)
	}
	// Slice straddling sample 2's end.
	slices = []Slice{{TrackID: 1, Offset: 1400, Size: 100}}
	_, err := Validate(standard(), nil, nil, slices, Limits{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeTrackSliceOutOfRange || fe.Offset != 1400 {
		t.Fatalf("err=%v", err)
	}
	// Slice in a gap between samples.
	slices = []Slice{{TrackID: 1, Offset: 0, Size: 10}}
	_, err = Validate(standard(), nil, nil, slices, Limits{})
	fe, _ = fault.From(err)
	if fe == nil || fe.Code != fault.CodeTrackSliceOutOfRange {
		t.Fatalf("err=%v", err)
	}
}

func TestSliceAbsentTrack(t *testing.T) {
	slices := []Slice{{TrackID: 4, Offset: 1000, Size: 10}}
	_, err := Validate(standard(), nil, nil, slices, Limits{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeTrackMissing {
		t.Fatalf("err=%v", err)
	}
}

func TestDuplicateTrackID(t *testing.T) {
	f := standard()
	f.Tracks = append(f.Tracks, f.Tracks[0])
	_, err := Validate(f, nil, nil, nil, Limits{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeTrackDuplicate {
		t.Fatalf("err=%v", err)
	}
}

func TestTooManyTracks(t *testing.T) {
	f := standard()
	f.Tracks = append(f.Tracks, f.Tracks[0])
	f.Tracks[1].TrackID = 2
	_, err := Validate(f, nil, nil, nil, Limits{MaxTracks: 1})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeTrackTooMany {
		t.Fatalf("err=%v", err)
	}
}

func TestNonExactTimescaleFloors(t *testing.T) {
	// Timescale 29.97-like integer rate forces a remainder.
	f := fileWith([]int64{0, 10}, []int32{5, 5}, []uint64{0, 1})
	f.Tracks[0].Timescale = 7
	tl, err := Validate(f, nil, nil, nil, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	// 1/7s at 90000 = 12857.14 -> 12857. The largest error comes from the
	// 1000-tick duration: 1000*90000/7 leaves remainder 6, i.e. 857142.
	if tl.Samples[1].Timestamp != 12857 {
		t.Fatalf("ts=%d", tl.Samples[1].Timestamp)
	}
	if tl.MaxAlignError != 857142 {
		t.Fatalf("err=%d", tl.MaxAlignError)
	}
	if tl.MaxAlignmentPerTick() >= 1 {
		t.Fatalf("error %v ticks", tl.MaxAlignmentPerTick())
	}
}

func TestBadTimescale(t *testing.T) {
	f := standard()
	f.Tracks[0].Timescale = 0
	_, err := Validate(f, nil, nil, nil, Limits{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeTrackBadTimescale {
		t.Fatalf("err=%v", err)
	}
}
