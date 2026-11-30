package mxf

import (
	"testing"

	"mediapipeline/internal/model"
)

func buildStream(t *testing.T, truncate int) []byte {
	t.Helper()
	var buf []byte
	buf = append(buf, EncodeTriplet(KeyTrackID(), []byte("A"))...)
	buf = append(buf, EncodeTriplet(KeyKind(), []byte(model.KindVideo))...)
	buf = append(buf, EncodeTriplet(KeyTimescale(), Encode32(25))...)
	buf = append(buf, EncodeTriplet(KeyDuration(), Encode64(100))...)
	buf = append(buf, EncodeTriplet(KeyRotation(), Encode32(90))...)
	crop := make([]byte, 16)
	copy(crop[0:4], Encode32(10))
	copy(crop[4:8], Encode32(20))
	copy(crop[8:12], Encode32(640))
	copy(crop[12:16], Encode32(360))
	buf = append(buf, EncodeTriplet(KeyCrop(), crop)...)
	color := []byte("nclx")
	color = append(color, Encode16(1)...)
	color = append(color, Encode16(2)...)
	color = append(color, Encode16(6)...)
	color = append(color, 1)
	buf = append(buf, EncodeTriplet(KeyColor(), color)...)
	if truncate >= 0 && truncate < len(buf) {
		buf = buf[:truncate]
	}
	return buf
}

func TestDecodeTrack(t *testing.T) {
	track, errs := DecodeTrack(buildStream(t, -1))
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if track.ID != "mxf-A" || track.Timescale != 25 || track.DurationTicks != 100 {
		t.Fatalf("track header wrong: %+v", track)
	}
	if track.DurationNS != 4_000_000_000 {
		t.Fatalf("duration = %d ns, want 4s", track.DurationNS)
	}
	if !track.Rotation.Set || track.Rotation.Value != 90 || track.Rotation.Offset < 0 {
		t.Fatalf("rotation not sourced: %+v", track.Rotation)
	}
	if !track.Crop.Set || track.Crop.Value.Width != 640 || track.Crop.Source == "" {
		t.Fatalf("crop not sourced: %+v", track.Crop)
	}
	if len(track.Colors) != 1 || track.Colors[0].Value.Primaries != 1 {
		t.Fatalf("colors wrong: %+v", track.Colors)
	}
}

func TestTruncatedKLV(t *testing.T) {
	full := buildStream(t, -1)
	// Cut inside the final colour triplet's payload.
	_, errs := DecodeTrack(full[:len(full)-3])
	if len(errs) != 1 {
		t.Fatalf("want 1 error, got %v", errs)
	}
	if errs[0].Code != model.CodeMXFTruncatedKLV || errs[0].Offset < 0 {
		t.Fatalf("want truncated error with offset, got %v", errs[0])
	}
	// A cut inside a key is also a truncation, not a bad key.
	_, errs = DecodeTrack(full[:5])
	if len(errs) != 1 || errs[0].Code != model.CodeMXFTruncatedKLV {
		t.Fatalf("want key truncation, got %v", errs)
	}
}

func TestUnknownKey(t *testing.T) {
	bad := make([]byte, keyLen)
	for i := range bad {
		bad[i] = 0xff
	}
	stream := EncodeTriplet(bad, []byte("x"))
	items, errs := Parse(stream)
	if len(items) != 1 || len(errs) != 1 || errs[0].Code != model.CodeMXFBadKey {
		t.Fatalf("want bad-key error, items=%d errs=%v", len(items), errs)
	}
}

func TestBERLengthRoundTrip(t *testing.T) {
	for _, n := range []int{0, 1, 127, 128, 300, 1 << 20} {
		enc := EncodeLength(n)
		got, _, err := DecodeLength(enc, 0)
		if err != nil || got != n {
			t.Fatalf("length %d round trip: got %d err %v", n, got, err)
		}
	}
}

// Encode16 supports the colour fixture payload.
func Encode16(v uint16) []byte {
	b := make([]byte, 2)
	b[0], b[1] = byte(v>>8), byte(v)
	return b
}
