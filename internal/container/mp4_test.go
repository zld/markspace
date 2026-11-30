package container

import (
	"bytes"
	"testing"

	"media-check/internal/codec"
	"media-check/internal/fault"
)

// buildH264 creates a small but structurally real H.264 sample set: SPS+PPS
// in the config box and length-prefixed IDR/delta slices in each sample.
func buildH264(t *testing.T) []byte {
	t.Helper()
	avcc := []byte{
		0x01, 0x42, 0x00, 0x1e, // configurationVersion, profile, compat, level
		0xff,                               // reserved(6)=63 | lengthSizeMinusOne=3
		0xe1,                               // reserved(3)=7 | numSPS=1
		0x00, 0x04, 0x67, 0x42, 0x00, 0x1e, // SPS
		0x01,                   // numPPS
		0x00, 0x02, 0x68, 0xce, // PPS
	}
	mk := func(nalType byte, payload byte) []byte {
		return []byte{0, 0, 0, 2, nalType, payload}
	}
	data, err := Build(BuildSpec{
		Codec: codec.H264, Timescale: 3000, Width: 64, Height: 36, NALLength: 4,
		ConfigBox: "avcC", Config: avcc,
		Samples: [][]byte{
			mk(0x65, 0x88), mk(0x41, 0x9a), mk(0x41, 0x9b),
			mk(0x65, 0x8a), mk(0x41, 0x9c),
		},
		KeySample:   []bool{true, false, false, true, false},
		SampleDelta: 300,
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestBuildAndParseRoundTrip(t *testing.T) {
	data := buildH264(t)
	file, err := Parse(bytes.NewReader(data), Limit{})
	if err != nil {
		t.Fatal(err)
	}
	if file.MajorBrand != "isom" {
		t.Fatalf("brand=%q", file.MajorBrand)
	}
	if len(file.Tracks) != 1 {
		t.Fatalf("tracks=%d", len(file.Tracks))
	}
	tr := file.Tracks[0]
	if tr.Handler != "vide" || tr.SampleEntry != "avc1" || tr.Codec != codec.H264 {
		t.Fatalf("track=%s", tr.Describe())
	}
	if tr.Timescale != 3000 || tr.Width != 64 || tr.Height != 36 {
		t.Fatalf("track=%s", tr.Describe())
	}
	if tr.NALLength != 4 {
		t.Fatalf("nal length=%d", tr.NALLength)
	}
	if len(tr.Samples) != 5 {
		t.Fatalf("samples=%d", len(tr.Samples))
	}
	if !tr.Samples[0].Keyframe || tr.Samples[1].Keyframe || !tr.Samples[3].Keyframe {
		t.Fatalf("key flags wrong: %+v", tr.Samples)
	}
	if tr.Samples[1].Timestamp != 300 || tr.Samples[4].Timestamp != 1200 {
		t.Fatalf("timestamps: %d %d", tr.Samples[1].Timestamp, tr.Samples[4].Timestamp)
	}
	if len(tr.ParamSets[7]) != 1 || len(tr.ParamSets[8]) != 1 {
		t.Fatalf("param sets: %v", tr.ParamSets)
	}
	// Sample bytes must be addressable exactly.
	got, err := ReadRange(bytes.NewReader(data), tr.Samples[3].Offset, int64(tr.Samples[3].Size))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte{0, 0, 0, 2, 0x65, 0x8a}) {
		t.Fatalf("sample bytes=%x", got)
	}
	// Same input, same bytes.
	again := buildH264(t)
	if !bytes.Equal(data, again) {
		t.Fatal("build is not deterministic")
	}
}

func TestParseMissingMoov(t *testing.T) {
	// ftyp only.
	ftyp := []byte{
		0, 0, 0, 16, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0, 0, 2, 0,
	}
	_, err := Parse(bytes.NewReader(ftyp), Limit{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeContainerMissingBox {
		t.Fatalf("err=%v", err)
	}
}

func TestParseTruncatedBox(t *testing.T) {
	data := buildH264(t)
	truncated := data[:len(data)/2]
	_, err := Parse(bytes.NewReader(truncated), Limit{})
	fe, _ := fault.From(err)
	if fe == nil {
		t.Fatal("expected error")
	}
	switch fe.Code {
	case fault.CodeContainerTruncated, fault.CodeContainerBadBox, fault.CodeContainerMissingBox:
	default:
		t.Fatalf("unexpected code %v", fe)
	}
}

func TestParseOversize(t *testing.T) {
	data := buildH264(t)
	_, err := Parse(bytes.NewReader(data), Limit{MaxBytes: 16})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeContainerOversize || fe.Offset != 16 {
		t.Fatalf("err=%v", err)
	}
}

func TestParseEmptyFile(t *testing.T) {
	_, err := Parse(bytes.NewReader(nil), Limit{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeContainerMissingBox {
		t.Fatalf("err=%v", err)
	}
}

func TestParseFileMissing(t *testing.T) {
	_, err := ParseFile("/nonexistent/x.mp4", Limit{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeContainerUnreadable {
		t.Fatalf("err=%v", err)
	}
}

func TestVideoTrack(t *testing.T) {
	file, err := Parse(bytes.NewReader(buildH264(t)), Limit{})
	if err != nil {
		t.Fatal(err)
	}
	tr, ok := file.VideoTrack()
	if !ok || tr.Handler != "vide" {
		t.Fatalf("vide track not found")
	}
}

func TestReadRangePastEOF(t *testing.T) {
	data := buildH264(t)
	_, err := ReadRange(bytes.NewReader(data), int64(len(data)-2), 10)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeContainerTruncated {
		t.Fatalf("err=%v", err)
	}
}
