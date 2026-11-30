package probe

import (
	"testing"

	"continuity/internal/fault"
	"continuity/internal/fixture"
)

func TestProbeValidCMAF(t *testing.T) {
	seg := fixture.Build(fixture.Spec{
		SequenceNumber:  7,
		TrackID:         1,
		BaseMediaTime:   90000,
		Timescale:       90000,
		SampleDurations: []uint32{3000, 1500, 4500}, // VFR
	})
	fp, err := Parse(seg, "seg.m4s")
	if err != nil {
		t.Fatal(err)
	}
	if fp.Sample.SequenceNumber != 7 || fp.Sample.TrackID != 1 {
		t.Fatalf("mfhd/tfhd not parsed: %+v", fp.Sample)
	}
	if fp.Sample.BaseMediaTime != 90000 {
		t.Fatalf("tfdt = %d", fp.Sample.BaseMediaTime)
	}
	if fp.Sample.Count != 3 || len(fp.Sample.Durations) != 3 {
		t.Fatalf("trun samples lost: %+v", fp.Sample)
	}
	wantDur := []uint32{3000, 1500, 4500}
	for i, d := range wantDur {
		if fp.Sample.Durations[i] != d {
			t.Fatalf("durations = %v", fp.Sample.Durations)
		}
	}
	if len(fp.Boxes) < 4 {
		t.Fatalf("expected ftyp/moof/traf/.../mdat boxes, got %+v", fp.Boxes)
	}
	// moof/traf must be recorded as nested boxes at the right depth
	var sawTraf, sawTfdt bool
	for _, b := range fp.Boxes {
		if b.Type == "traf" && b.Depth == 1 {
			sawTraf = true
		}
		if b.Type == "tfdt" && b.Depth == 2 {
			sawTfdt = true
		}
	}
	if !sawTraf || !sawTfdt {
		t.Fatalf("nested box depths wrong: %+v", fp.Boxes)
	}
}

func TestProbeTruncatedHeaderReportsOffsetZero(t *testing.T) {
	seg := fixture.TruncateHeader(fixture.Build(fixture.Spec{
		SequenceNumber: 1, SampleDurations: []uint32{100},
	}))
	_, err := Parse(seg, "broken.m4s")
	var fe *fault.Error
	if !asFault(err, &fe) {
		t.Fatalf("expected fault error, got %v", err)
	}
	if fe.Kind != fault.KindTruncated {
		t.Fatalf("kind = %s, want truncated", fe.Kind)
	}
	if fe.Offset != 0 {
		t.Fatalf("original offset = %d, want 0", fe.Offset)
	}
}

func TestProbeIllegalBoxSizeReportsOriginalOffset(t *testing.T) {
	seg, off := fixture.CorruptBoxSize(fixture.Build(fixture.Spec{
		SequenceNumber: 1, SampleDurations: []uint32{100},
	}))
	_, err := Parse(seg, "oversize.m4s")
	var fe *fault.Error
	if !asFault(err, &fe) || fe.Kind != fault.KindInvalidBox {
		t.Fatalf("err = %v, want invalid box", err)
	}
	if fe.Offset != off {
		t.Fatalf("offset = %d, want %d", fe.Offset, off)
	}
}

func TestRemuxChangesStructureOnly(t *testing.T) {
	spec := fixture.Spec{SequenceNumber: 3, SampleDurations: []uint32{100, 200}}
	original := fixture.Build(spec)
	remuxed := fixture.RemuxOnly(original)
	a, err := Parse(original, "a.m4s")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Parse(remuxed, "b.m4s")
	if err != nil {
		t.Fatal(err)
	}
	if a.Payload != b.Payload {
		t.Fatal("media payload hash must survive a packaging-only change")
	}
	if a.Structure == b.Structure {
		t.Fatal("structure hash must change when packaging boxes are added")
	}
}

func TestContentChangeChangesPayload(t *testing.T) {
	a, _ := Parse(fixture.Build(fixture.Spec{
		SequenceNumber: 1, BaseMediaTime: 0, SampleDurations: []uint32{100},
	}), "a.m4s")
	b, _ := Parse(fixture.Build(fixture.Spec{
		SequenceNumber: 1, BaseMediaTime: 50, SampleDurations: []uint32{100},
	}), "b.m4s")
	if a.Payload == b.Payload {
		t.Fatal("changed base media time must change payload fingerprint")
	}
}

func asFault(err error, target **fault.Error) bool {
	for err != nil {
		if fe, ok := err.(*fault.Error); ok {
			*target = fe
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
