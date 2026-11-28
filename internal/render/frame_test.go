package render

import (
	"testing"

	"mediasync/internal/bitstream"
	"mediasync/internal/fault"
)

func renderFixture(t *testing.T, damageLast bool) (bitstream.ScanResult, []byte) {
	t.Helper()
	var stream []byte
	for i := 0; i < 4; i++ {
		stream = append(stream, 0, 0, 0, 1, 0x65, byte(0x80+i), 0x11, 0x22, 0x33)
	}
	scan, err := bitstream.Scan(bitstream.CodecH264, stream, int64(len(stream)))
	if err != nil {
		t.Fatal(err)
	}
	if scan.Frames != 4 || scan.Keyframes != 4 {
		t.Fatalf("fixture frames = %d keys = %d", scan.Frames, scan.Keyframes)
	}
	if damageLast {
		scan.Units[len(scan.Units)-1].Complete = false
		scan.Units[len(scan.Units)-1].SliceHeaderComplete = false
	}
	return scan, stream
}

func TestRenderDeterministic(t *testing.T) {
	scan, stream := renderFixture(t, false)
	st1, h1, rep1 := Render(scan, stream, 16, 9)
	st2, h2, rep2 := Render(scan, stream, 16, 9)
	if rep1.HasErrors() || rep2.HasErrors() {
		t.Fatalf("unexpected faults: %+v", rep1.Faults)
	}
	if st1 != st2 {
		t.Fatalf("stats differ between runs: %+v vs %+v", st1, st2)
	}
	if SequenceHash(h1) != SequenceHash(h2) {
		t.Fatal("sequence hash is not deterministic")
	}
	if st1.Frames != 4 || !st1.Complete {
		t.Fatalf("stats = %+v", st1)
	}
	for _, v := range []float64{st1.MeanR, st1.MeanG, st1.MeanB, st1.MeanLuma} {
		if v != v || v < 0 || v > 255 {
			t.Fatalf("non-finite or out-of-range mean: %+v", st1)
		}
	}
	if h1[0].SHA256 == h1[1].SHA256 {
		t.Fatal("distinct frame payloads must hash differently")
	}
}

func TestRenderDamagedFrameNotComplete(t *testing.T) {
	scan, stream := renderFixture(t, true)
	st, hashes, rep := Render(scan, stream, 8, 8)
	if st.Complete {
		t.Fatal("damaged sequence must not report complete")
	}
	if st.Damaged != 1 || st.Frames != 3 {
		t.Fatalf("stats = %+v", st)
	}
	last := hashes[len(hashes)-1]
	if !last.Damaged {
		t.Fatalf("last frame not marked damaged: %+v", last)
	}
	if !rep.HasErrors() {
		t.Fatal("damaged frame must produce a fault")
	}
	found := false
	for _, f := range rep.Faults {
		if f.Kind == fault.KindTruncatedSegment && f.Bytes != nil && f.Bytes.Start == last.ByteRange.Start {
			found = true
		}
	}
	if !found {
		t.Fatalf("damaged frame fault not located: %+v", rep.Faults)
	}
	// The damaged frame's hash must differ from a healthy render.
	scan2, stream2 := renderFixture(t, false)
	_, healthy, _ := Render(scan2, stream2, 8, 8)
	if healthy[len(healthy)-1].SHA256 == last.SHA256 {
		t.Fatal("damaged frame hash collides with healthy frame hash")
	}
}

func TestRenderRejectsHugeDimensionsAndEmptyInput(t *testing.T) {
	scan, stream := renderFixture(t, false)
	if _, _, rep := Render(scan, stream, 100000, 100000); !rep.HasErrors() {
		t.Fatal("oversized render not rejected")
	}
	empty := bitstream.ScanResult{}
	_, hashes, rep := Render(empty, nil, 4, 4)
	if len(hashes) != 0 || !rep.HasErrors() {
		t.Fatalf("empty scan should fail cleanly: %+v", rep.Faults)
	}
}
