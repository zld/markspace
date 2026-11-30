package ingest

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mediapack/internal/model"
)

func sampleMP4(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "video.mp4")
	err := WriteMP4(p, []MP4TrackSpec{
		{Kind: KindVideo, TrackID: 1, Timescale: 30000, Width: 640, Height: 360,
			Rotation: 90, Crop: &Crop{Top: 2, Left: 4, Bottom: 2, Right: 4},
			Color: &NCLX{Primaries: 1, Transfer: 1, Matrix: 1}, ColorAlt: "bt2020",
			Timing: []SampleTiming{{Delta: 1001, Count: 12}}},
		{Kind: KindAudio, TrackID: 2, Timescale: 48000, Layout: "stereo",
			SampleRate: 48000},
	})
	if err != nil {
		t.Fatalf("WriteMP4: %v", err)
	}
	return p
}

func TestMP4RoundTrip(t *testing.T) {
	f, err := ParseMP4(sampleMP4(t))
	if err != nil {
		t.Fatalf("ParseMP4: %v", err)
	}
	if len(f.Tracks) != 2 {
		t.Fatalf("tracks = %d, want 2", len(f.Tracks))
	}
	v := f.Tracks[0]
	if v.Kind != KindVideo || v.TrackID != 1 || v.Timescale != 30000 {
		t.Fatalf("video track: %+v", v)
	}
	if v.Rotation == nil || v.Rotation.Value != 90 ||
		!strings.Contains(v.Rotation.Source, "tkhd[0].matrix") {
		t.Fatalf("rotation: %+v", v.Rotation)
	}
	if v.Crop == nil || v.Crop.Value.Left != 4 || !strings.Contains(v.Crop.Source, "crop") {
		t.Fatalf("crop: %+v", v.Crop)
	}
	if v.ColorStatus != ColorUnresolved || len(v.Color) != 2 {
		t.Fatalf("color conflict not preserved: %+v", v.Color)
	}
	if v.Color[0].Value != "bt709" || v.Color[1].Value != "bt2020" {
		t.Fatalf("color values: %+v", v.Color)
	}
	if n := v.SampleCount(); n != 12 {
		t.Fatalf("samples = %d, want 12", n)
	}
	a := f.Tracks[1]
	if a.Kind != KindAudio || a.SampleRate == nil || a.SampleRate.Value != 48000 {
		t.Fatalf("audio track: %+v", a)
	}
	if a.Layout == nil || a.Layout.Value != "stereo" {
		t.Fatalf("layout: %+v", a.Layout)
	}
}

func TestMP4TruncatedBox(t *testing.T) {
	p := sampleMP4(t)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	short := p + ".trunc"
	if err := os.WriteFile(short, data[:len(data)-10], 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = ParseMP4(short)
	var me *model.Error
	if !asModel(err, &me) {
		t.Fatalf("want *model.Error, got %v", err)
	}
	if me.Code != model.CodeTruncated && me.Code != model.CodeOutOfRange {
		t.Fatalf("code = %s", me.Code)
	}
	if me.Offset < 0 || me.Path == "" {
		t.Fatalf("missing offset/path: %+v", me)
	}
}

func TestMP4BoxSizeOutOfRange(t *testing.T) {
	p := sampleMP4(t)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	// Inflate the moov box size so it exceeds the file.
	moov := int(binary.BigEndian.Uint32(data[0:4])) // ftyp size
	data[moov+0] = 0xFF
	data[moov+1] = 0xFF
	data[moov+2] = 0xFF
	data[moov+3] = 0x7F
	bad := p + ".bad"
	if err := os.WriteFile(bad, data, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = ParseMP4(bad)
	var me *model.Error
	if !asModel(err, &me) || me.Code != model.CodeOutOfRange {
		t.Fatalf("want out_of_range, got %v", err)
	}
	if !strings.Contains(me.Path, ".size") {
		t.Fatalf("path = %s", me.Path)
	}
}

func sampleMXF(t *testing.T, corrupt string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "clip.mxf")
	err := WriteMXF(p, MXFSpec{
		Video: []MXFVideoSpec{{TrackID: 11, Timescale: 25, Width: 320, Height: 180,
			Rotation: 0, Crop: Crop{Top: 1, Left: 1, Bottom: 1, Right: 1},
			Color: "bt709", ColorAlt: "bt2020", Delta: 1, Count: 12}},
		Audio:   []MXFAudioSpec{{TrackID: 12, SampleRate: 44100, Layout: "5.1"}},
		Corrupt: corrupt,
	})
	if err != nil {
		t.Fatalf("WriteMXF: %v", err)
	}
	return p
}

func TestMXFRoundTrip(t *testing.T) {
	f, err := ParseMXF(sampleMXF(t, ""))
	if err != nil {
		t.Fatalf("ParseMXF: %v", err)
	}
	if len(f.Tracks) != 2 {
		t.Fatalf("tracks = %d, want 2", len(f.Tracks))
	}
	v := f.Tracks[0]
	if v.ColorStatus != ColorUnresolved || len(v.Color) != 2 {
		t.Fatalf("color conflict not preserved: %+v", v.Color)
	}
	if v.Crop == nil || v.Crop.Value.Top != 1 {
		t.Fatalf("crop: %+v", v.Crop)
	}
	a := f.Tracks[1]
	if a.Layout == nil || a.Layout.Value != "5.1" || a.SampleRate.Value != 44100 {
		t.Fatalf("audio: %+v", a)
	}
}

func TestMXFKLVLengthOutOfRange(t *testing.T) {
	_, err := ParseMXF(sampleMXF(t, "mxf-klv-length"))
	var me *model.Error
	if !asModel(err, &me) || me.Code != model.CodeOutOfRange {
		t.Fatalf("want out_of_range, got %v", err)
	}
	if !strings.HasSuffix(me.Path, ".length") || me.Offset < 0 {
		t.Fatalf("missing offset/path: %+v", me)
	}
}

func TestMXFTruncatedKey(t *testing.T) {
	p := sampleMXF(t, "")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	short := p + ".trunc"
	// Leave only 8 bytes of the final KLV's 16-byte key.
	lastKLV := 16 + 5 + mxfAudioValueLen
	if err := os.WriteFile(short, data[:len(data)-lastKLV+8], 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = ParseMXF(short)
	var me *model.Error
	if !asModel(err, &me) || me.Code != model.CodeTruncated {
		t.Fatalf("want truncated, got %v", err)
	}
	if me.Offset < 0 || me.Path == "" {
		t.Fatalf("missing offset/path: %+v", me)
	}
}

func asModel(err error, out **model.Error) bool {
	if err == nil {
		return false
	}
	if me, ok := err.(*model.Error); ok {
		*out = me
		return true
	}
	return false
}
