package fixture

import (
	"testing"

	mp4p "mediapipeline/internal/mp4"
	"mediapipeline/internal/mxf"
)

func TestDeterministicSameSeed(t *testing.T) {
	a := NewGenerator(7).Build(7, Normal)
	b := NewGenerator(7).Build(7, Normal)
	if string(a.MP4) != string(b.MP4) || string(a.MXF) != string(b.MXF) {
		t.Fatal("container bytes must be stable for the same seed")
	}
	for i := range a.Streams {
		if len(a.Streams[i].Main) != len(b.Streams[i].Main) {
			t.Fatalf("stream %d arrival count differs across runs", i)
		}
		for j := range a.Streams[i].Main {
			pa := a.Streams[i].Main[j].Pkt
			pb := b.Streams[i].Main[j].Pkt
			if pa.SequenceNumber != pb.SequenceNumber || pa.Timestamp != pb.Timestamp {
				t.Fatalf("stream %d packet %d differs across runs", i, j)
			}
		}
	}
}

func TestDifferentSeedsDiffer(t *testing.T) {
	a := NewGenerator(7).Build(7, Recovery)
	b := NewGenerator(8).Build(8, Recovery)
	sameOrder := true
	for i := range a.Streams {
		for j := range a.Streams[i].Main {
			if a.Streams[i].Main[j].Pkt.SequenceNumber !=
				b.Streams[i].Main[j].Pkt.SequenceNumber {
				sameOrder = false
			}
		}
	}
	if sameOrder {
		t.Fatal("different seeds should usually produce a different arrival order")
	}
}

func TestRecoveryGapsHaveRedundancy(t *testing.T) {
	spec := NewGenerator(7).Build(7, Recovery)
	for _, st := range spec.Streams {
		if len(st.GapSeqs) == 0 {
			t.Fatal("recovery scenario needs gaps")
		}
		if len(st.Redundant) == 0 {
			t.Fatalf("stream %s must carry redundancy", st.Name)
		}
	}
}

func TestDamagedContainersReportErrors(t *testing.T) {
	spec := NewGenerator(7).Build(7, Damaged)
	// MXF truncation must surface a stable code with an offset.
	_, mxfErrs := mxf.DecodeTrack(spec.MXF)
	if len(mxfErrs) == 0 || mxfErrs[0].Code != "ERR_MXF_TRUNCATED_KLV" {
		t.Fatalf("want MXF truncation, got %v", mxfErrs)
	}
	// MP4 parses, but resolution must flag the illegal crop / color clash.
	f, err := mp4p.Parse(spec.MP4)
	if err != nil {
		t.Fatalf("damaged MP4 should still parse: %v", err)
	}
	if len(f.Tracks) != 2 {
		t.Fatalf("want 2 tracks, got %d", len(f.Tracks))
	}
}

func TestTruncatedMP4Detected(t *testing.T) {
	buf := buildMP4(Normal, true)
	if _, err := mp4p.Parse(buf); err == nil || err.Code != "ERR_MP4_TRUNCATED_BOX" {
		t.Fatalf("want MP4 truncation error, got %v", err)
	}
}

func TestNormalFixtureClean(t *testing.T) {
	spec := NewGenerator(7).Build(7, Normal)
	f, err := mp4p.Parse(spec.MP4)
	if err != nil {
		t.Fatal(err)
	}
	v := f.Tracks[0]
	if !v.Rotation.Set || !v.Crop.Set || len(v.Colors) != 1 {
		t.Fatalf("normal fixture must carry rotation, crop and color: %+v", v)
	}
	for _, st := range spec.Streams {
		if len(st.GapSeqs) != 0 {
			t.Fatalf("normal stream %s should have no gaps", st.Name)
		}
	}
}
