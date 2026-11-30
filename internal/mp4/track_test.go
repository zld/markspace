package mp4

import (
	"testing"

	"mediapipeline/internal/model"
)

func sampleTracks() []TrakSpec {
	return []TrakSpec{
		{
			ID: 1, Timescale: 24000, Duration: 96000, Width: 1920, Height: 1080,
			Rotation: 90,
			Crop:     &[4]uint32{10, 20, 640, 360},
			Colors:   [][4]any{{1, 2, 6, false}, {1, 2, 6, true}},
		},
		{
			ID: 2, Timescale: 48000, Duration: 192000, Audio: true,
		},
	}
}

func TestParseFixture(t *testing.T) {
	f, err := Parse(BuildFile(sampleTracks()))
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}
	if len(f.Tracks) != 2 {
		t.Fatalf("want 2 tracks, got %d", len(f.Tracks))
	}
	v, a := f.Tracks[0], f.Tracks[1]
	if v.ID != "mp4-1" || v.Kind != model.KindVideo || a.Kind != model.KindAudio {
		t.Fatalf("track identity wrong: %+v / %+v", v, a)
	}
	if v.Timescale != 24000 || v.DurationTicks != 96000 {
		t.Fatalf("mdhd wrong: %+v", v)
	}
	if v.DurationNS != 4_000_000_000 {
		t.Fatalf("duration = %d, want 4s", v.DurationNS)
	}
	if v.Width != 1920 || v.Height != 1080 {
		t.Fatalf("dimensions wrong: %dx%d", v.Width, v.Height)
	}
	if !v.Rotation.Set || v.Rotation.Value != 90 || v.Rotation.Source != "mp4:tkhd" {
		t.Fatalf("rotation not retained with source: %+v", v.Rotation)
	}
	if !v.Crop.Set || v.Crop.Value != (model.Crop{X: 10, Y: 20, Width: 640, Height: 360}) ||
		v.Crop.Source != "mp4:crp0" || v.Crop.Offset < 0 {
		t.Fatalf("crop not retained with source/offset: %+v", v.Crop)
	}
	if len(v.Colors) != 2 || v.Colors[0].Value.Primaries != 1 || v.Colors[1].Value.FullRange != true {
		t.Fatalf("colors not retained: %+v", v.Colors)
	}
}

func TestAllRotations(t *testing.T) {
	for _, deg := range []int{0, 90, 180, 270} {
		f, err := Parse(BuildFile([]TrakSpec{{
			ID: 1, Timescale: 1000, Duration: 1000, Width: 100, Height: 100, Rotation: deg,
		}}))
		if err != nil {
			t.Fatalf("deg %d parse: %v", deg, err)
		}
		if got := f.Tracks[0].Rotation.Value; got != model.Rotation(deg) {
			t.Fatalf("deg %d decoded as %d", deg, got)
		}
	}
}

func TestTruncatedBox(t *testing.T) {
	buf := BuildFile(sampleTracks())
	// Drop the last 10 bytes so the final box header promises more payload
	// than the stream contains.
	f, err := Parse(buf[:len(buf)-10])
	if err == nil {
		t.Fatalf("want truncation error, got tracks=%d", len(f.Tracks))
	}
	if err.Code != model.CodeMP4TruncatedBox || err.Offset < 0 {
		t.Fatalf("want stable truncation code with offset, got %v", err)
	}
}

func TestBadCropBox(t *testing.T) {
	// A crp0 with a short payload is a malformed box rather than a crop error.
	short := Container("moov", Container("trak",
		Container("mdia", Container("minf", Container("stbl", Box("crp0", []byte{0, 1, 2}))))))
	_, err := Parse(append(Box("ftyp", []byte("isom")), short...))
	if err == nil || err.Code != model.CodeMP4BadBox {
		t.Fatalf("want %s, got %v", model.CodeMP4BadBox, err)
	}
}
