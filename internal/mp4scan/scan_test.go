package mp4scan

import (
	"bytes"
	"testing"

	"mediakernel/internal/fault"
	"mediakernel/internal/synth"
)

func videoSpec() synth.TrackSpec {
	h := [4]byte{'v', 'i', 'd', 'e'}
	return synth.TrackSpec{
		ID: 1, Handler: h, Timescale: 90000,
		Samples: []synth.SampleSpec{
			{Delta: 3000, Body: []byte("frame-000")},
			{Delta: 3000, Body: []byte("frame-001")},
			{Delta: 3000, Body: []byte("frame-002-longer")},
			{Delta: 3000, Body: []byte("f3")},
		},
		Keyframes: []uint32{1, 3},
	}
}

func TestScanSingleTrack(t *testing.T) {
	mp4Bytes, err := synth.BuildMP4([]synth.TrackSpec{videoSpec()})
	if err != nil {
		t.Fatal(err)
	}
	c, err := Scan(bytes.NewReader(mp4Bytes))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Tracks) != 1 || c.MovieTimescale != 1000 || len(c.Mdat) != 1 {
		t.Fatalf("container = %+v", c)
	}
	tr := c.Tracks[0]
	if tr.ID != 1 || tr.Timescale != 90000 || tr.Handler != "vide" {
		t.Fatalf("track header wrong: %+v", tr)
	}
	if len(tr.Samples) != 4 {
		t.Fatalf("samples = %d", len(tr.Samples))
	}
	// Offsets must be absolute, ordered, and point at the exact bytes.
	mdatStart := c.Mdat[0].Start
	for i, sm := range tr.Samples {
		want := videoSpec().Samples[i].Body
		got := mp4Bytes[sm.FileOffset : sm.FileOffset+uint64(sm.Size)]
		if string(got) != string(want) {
			t.Fatalf("sample %d bytes %q want %q", i, got, want)
		}
		if sm.FileOffset < mdatStart {
			t.Fatalf("sample offset outside mdat")
		}
		if sm.DTSStart != uint64(i)*3000 || sm.DTSEnd != uint64(i+1)*3000 {
			t.Fatalf("sample %d dts [%d,%d)", i, sm.DTSStart, sm.DTSEnd)
		}
	}
	if !tr.Samples[0].Keyframe || tr.Samples[1].Keyframe ||
		!tr.Samples[2].Keyframe || tr.Samples[3].Keyframe {
		t.Fatal("keyframe flags wrong")
	}
}

func TestScanMultiTrackOffsets(t *testing.T) {
	v := videoSpec()
	v.ID = 1
	a := synth.TrackSpec{
		ID: 2, Handler: [4]byte{'s', 'o', 'u', 'n'}, Timescale: 48000,
		Samples: []synth.SampleSpec{
			{Delta: 1024, Body: []byte("audio-0")},
			{Delta: 1024, Body: []byte("audio-1")},
		},
	}
	mp4Bytes, err := synth.BuildMP4([]synth.TrackSpec{v, a})
	if err != nil {
		t.Fatal(err)
	}
	c, err := Scan(bytes.NewReader(mp4Bytes))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Tracks) != 2 {
		t.Fatalf("tracks = %d", len(c.Tracks))
	}
	// Every sample's claimed bytes must stay inside the file.
	for _, tr := range c.Tracks {
		for _, sm := range tr.Samples {
			if sm.FileOffset+uint64(sm.Size) > uint64(len(mp4Bytes)) {
				t.Fatalf("sample exceeds file: %+v", sm)
			}
		}
	}
	// Audio chunk starts right after video payload inside mdat.
	if c.Tracks[1].Samples[0].FileOffset !=
		c.Mdat[0].Start+uint64(payloadLen(v)) {
		t.Fatal("second track chunk offset wrong")
	}
}

func TestEmptyInput(t *testing.T) {
	_, err := Scan(bytes.NewReader(nil))
	if fe := fault.AsError(err); fe == nil || fe.Code != fault.CodeEmptyInput || fe.Offset != 0 {
		t.Fatalf("want empty input at 0, got %v", err)
	}
}

func TestTruncatedHeaderOffset(t *testing.T) {
	mp4Bytes, _ := synth.BuildMP4([]synth.TrackSpec{videoSpec()})
	// Cut the file inside the final mdat box: error must point at EOF.
	cut := len(mp4Bytes) - 7
	_, err := Scan(bytes.NewReader(mp4Bytes[:cut]))
	fe := fault.AsError(err)
	if fe == nil || fe.Code != fault.CodeTruncatedContainer {
		t.Fatalf("want truncated container, got %v", err)
	}
	if diff := fe.Offset - int64(cut); diff < 0 || diff > 1 {
		t.Fatalf("offset %d not within 1 byte of cut %d", fe.Offset, cut)
	}
}

func TestCorruptBoxSize(t *testing.T) {
	mp4Bytes, _ := synth.BuildMP4([]synth.TrackSpec{videoSpec()})
	bad := append([]byte(nil), mp4Bytes...)
	// Ftyp declares an enormous size extending past EOF.
	bad[2] = 0x7f
	_, err := Scan(bytes.NewReader(bad))
	if fe := fault.AsError(err); fe == nil || fe.Code != fault.CodeTruncatedContainer {
		t.Fatalf("want truncation from lying box size, got %v", err)
	}
}

func TestCorruptSampleTable(t *testing.T) {
	mp4Bytes, _ := synth.BuildMP4([]synth.TrackSpec{videoSpec()})
	bad := append([]byte(nil), mp4Bytes...)
	// Corrupt the stsz entry count so table validation must reject it.
	idx := bytes.Index(bad, []byte("stsz"))
	if idx < 0 {
		t.Fatal("stsz not found")
	}
	// stsz: 8 hdr + 4 fullbox; count fields start at idx+8.
	bad[idx+8+4] = 0xff // huge SampleSize high byte -> const size path mismatch
	_, err := Scan(bytes.NewReader(bad))
	if fe := fault.AsError(err); fe == nil || fe.Code != fault.CodeCorruptBox {
		t.Fatalf("want corrupt box, got %v", err)
	}
}

func TestDuplicateTrackRejected(t *testing.T) {
	v := videoSpec()
	dup := videoSpec() // same track id 1
	mp4Bytes, err := synth.BuildMP4([]synth.TrackSpec{v, dup})
	if err != nil {
		t.Fatal(err)
	}
	_, err = Scan(bytes.NewReader(mp4Bytes))
	if fe := fault.AsError(err); fe == nil || fe.Code != fault.CodeDuplicateTrack {
		t.Fatalf("want duplicate track fault, got %v", err)
	}
}

func TestTruncatedAtZeroLengthBox(t *testing.T) {
	// A four-byte fragment cannot hold any box header.
	_, err := Scan(bytes.NewReader([]byte{0, 0, 0, 10}))
	if fe := fault.AsError(err); fe == nil || fe.Code != fault.CodeTruncatedContainer || fe.Offset != 0 {
		t.Fatalf("want truncation at 0, got %v", err)
	}
}

func bodyOf(tr synth.TrackSpec) []byte {
	var out []byte
	for _, s := range tr.Samples {
		out = append(out, s.Body...)
	}
	return out
}

func payloadLen(tr synth.TrackSpec) int { return len(bodyOf(tr)) }
