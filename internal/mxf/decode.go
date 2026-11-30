package mxf

import (
	"encoding/binary"

	"mediapipeline/internal/clock"
	"mediapipeline/internal/model"
)

// DecodeTrack parses a fixture MXF byte stream into one unified track
// description. Parse-level errors are attached to the track and parsing
// continues for the well-formed prefix, so callers still get partial data
// alongside the stable error codes.
func DecodeTrack(buf []byte) (*model.TrackDesc, []*model.MediaError) {
	items, errs := Parse(buf)
	track := &model.TrackDesc{ID: "mxf-0", Kind: model.KindVideo, Format: "mxf"}
	for _, it := range items {
		switch string(it.Key) {
		case string(keyTrackID):
			track.ID = "mxf-" + string(it.Value)
		case string(keyKind):
			track.Kind = model.TrackKind(it.Value)
		case string(keyTimescale):
			track.Timescale = be32(it.Value)
		case string(keyDuration):
			track.DurationTicks = be64(it.Value)
		case string(keyRotation):
			track.Rotation = model.Sourced[model.Rotation]{
				Value: model.Rotation(be32(it.Value)), Source: keyName(it.Key), Offset: it.Offset, Set: true,
			}
		case string(keyCrop):
			track.Crop = model.Sourced[model.Crop]{
				Value: decodeCrop(it.Value), Source: keyName(it.Key), Offset: it.Offset, Set: true,
			}
		case string(keyColor):
			track.Colors = append(track.Colors, model.Sourced[model.ColorDesc]{
				Value: decodeColor(it.Value), Source: keyName(it.Key), Offset: it.Offset, Set: true,
			})
		case string(keyDimensions):
			track.Width, track.Height = decodeDims(it.Value)
		}
	}
	if track.Timescale > 0 {
		track.DurationNS = int64(clock.FromTicks(track.DurationTicks, track.Timescale))
	}
	track.Errors = append(track.Errors, errs...)
	return track, errs
}

// EncodeTriplet builds one KLV triplet for the fixture generator.
func EncodeTriplet(key []byte, value []byte) []byte {
	out := make([]byte, 0, len(key)+8+len(value))
	out = append(out, key...)
	out = append(out, EncodeLength(len(value))...)
	return append(out, value...)
}

func decodeCrop(b []byte) model.Crop {
	return model.Crop{X: be32(b[0:4]), Y: be32(b[4:8]), Width: be32(b[8:12]), Height: be32(b[12:16])}
}

func decodeColor(b []byte) model.ColorDesc {
	return model.ColorDesc{
		Tag:       string(b[0:4]),
		Primaries: be16(b[4:6]), Transfer: be16(b[6:8]), Matrix: be16(b[8:10]),
		FullRange: len(b) > 10 && b[10] == 1,
	}
}

func decodeDims(b []byte) (uint32, uint32) { return be32(b[0:4]), be32(b[4:8]) }

// Key accessors for the fixture generator.
func KeyRotation() []byte   { return append([]byte(nil), keyRotation...) }
func KeyCrop() []byte       { return append([]byte(nil), keyCrop...) }
func KeyColor() []byte      { return append([]byte(nil), keyColor...) }
func KeyTrackID() []byte    { return append([]byte(nil), keyTrackID...) }
func KeyKind() []byte       { return append([]byte(nil), keyKind...) }
func KeyTimescale() []byte  { return append([]byte(nil), keyTimescale...) }
func KeyDuration() []byte   { return append([]byte(nil), keyDuration...) }
func KeyDimensions() []byte { return append([]byte(nil), keyDimensions...) }

func be16(b []byte) uint16 { return binary.BigEndian.Uint16(b) }
func be32(b []byte) uint32 { return binary.BigEndian.Uint32(b) }
func be64(b []byte) uint64 { return binary.BigEndian.Uint64(b) }

// Encode32/Encode64 are helpers for fixture value encoding.
func Encode32(v uint32) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, v); return b }
func Encode64(v uint64) []byte { b := make([]byte, 8); binary.BigEndian.PutUint64(b, v); return b }
