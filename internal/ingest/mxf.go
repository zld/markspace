package ingest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"

	"mediapack/internal/model"
)

// MXF subset: a file is a sequence of KLVs (16-byte key, BER length,
// value). The first KLV of each partition carries the partition-pack key;
// the remaining keys below are the project-defined metadata set.
var (
	mxfKeyPrefix    = []byte{0x06, 0x0E, 0x2B, 0x34}
	mxfKeyPartition = []byte{0x06, 0x0E, 0x2B, 0x34, 0x02, 0x05, 0x01, 0x01, 0x0D, 0x01, 0x02, 0x01, 0x01, 0x02, 0x04, 0x00}
	mxfKeyVideo     = []byte{0x06, 0x0E, 0x2B, 0x34, 0x02, 0x53, 0x01, 0x01, 0x0D, 0x01, 0x01, 0x01, 0x01, 0x01, 0x48, 0x00}
	mxfKeyAudio     = []byte{0x06, 0x0E, 0x2B, 0x34, 0x02, 0x53, 0x01, 0x01, 0x0D, 0x01, 0x01, 0x01, 0x01, 0x02, 0x48, 0x00}
	mxfKeyColorAlt  = []byte{0x06, 0x0E, 0x2B, 0x34, 0x02, 0x53, 0x01, 0x01, 0x0D, 0x01, 0x01, 0x01, 0x01, 0x03, 0x48, 0x00}
)

// Value layout sizes of the project-defined KLV set.
const (
	mxfVideoValueLen = 4*13 + 16 // ids, geometry, rotation, crop, timing + color string
	mxfAudioValueLen = 4*2 + 16  // trackID, sampleRate + layout string
	mxfColorValueLen = 4 + 16    // trackID + color string
)

// ParseMXF reads the project MXF subset from path. Truncated keys,
// malformed BER lengths and lengths exceeding the remaining file are
// reported with the file offset and the KLV field path.
func ParseMXF(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, model.New(model.CodeIO, "mxf:file", -1, "read %s: %v", path, err)
	}
	f := &File{Path: path, Format: "mxf"}
	byID := map[uint32]*TrackMeta{}
	partition := -1
	klv := 0
	off := int64(0)
	for off < int64(len(data)) {
		base := fmt.Sprintf("mxf:partition[%d]/klv[%d]", max(partition, 0), klv)
		if int64(len(data))-off < 16 {
			return nil, model.New(model.CodeTruncated, base+".key", off,
				"truncated KLV key: %d bytes left", int64(len(data))-off)
		}
		key := data[off : off+16]
		if !bytes.HasPrefix(key, mxfKeyPrefix) {
			return nil, model.New(model.CodeCorrupt, base+".key", off,
				"bad KLV key prefix %x", key[:4])
		}
		off += 16
		length, n, err := mxfBERLength(data, off, base)
		if err != nil {
			return nil, err
		}
		off += n
		if length > uint64(int64(len(data))-off) {
			return nil, model.New(model.CodeOutOfRange, base+".length", off-n,
				"KLV length %d exceeds %d remaining bytes", length, int64(len(data))-off)
		}
		value := data[off : off+int64(length)]
		off += int64(length)

		switch {
		case bytes.Equal(key, mxfKeyPartition):
			partition++
		case bytes.Equal(key, mxfKeyVideo):
			t, err := mxfVideoTrack(path, value, base)
			if err != nil {
				return nil, err
			}
			f.Tracks = append(f.Tracks, t)
			byID[t.TrackID] = t
		case bytes.Equal(key, mxfKeyAudio):
			t, err := mxfAudioTrack(path, value, base)
			if err != nil {
				return nil, err
			}
			f.Tracks = append(f.Tracks, t)
			byID[t.TrackID] = t
		case bytes.Equal(key, mxfKeyColorAlt):
			if err := mxfColorAlt(byID, value, base); err != nil {
				return nil, err
			}
		}
		klv++
	}
	if partition < 0 {
		return nil, model.New(model.CodeCorrupt, "mxf:partition", 0, "no partition pack found")
	}
	for i, t := range f.Tracks {
		t.TrackIndex = i
	}
	return f, nil
}

// mxfBERLength decodes a BER length at data[off:]: short form, or the
// long form 0x83 followed by a 4-byte big-endian length.
func mxfBERLength(data []byte, off int64, base string) (uint64, int64, error) {
	if int64(len(data))-off < 1 {
		return 0, 0, model.New(model.CodeTruncated, base+".length", off, "missing BER length")
	}
	b := data[off]
	if b < 0x80 {
		return uint64(b), 1, nil
	}
	if b != 0x83 {
		return 0, 0, model.New(model.CodeUnsupported, base+".length", off,
			"unsupported BER long form 0x%02x", b)
	}
	if int64(len(data))-off < 5 {
		return 0, 0, model.New(model.CodeTruncated, base+".length", off,
			"truncated BER long-form length")
	}
	return uint64(binary.BigEndian.Uint32(data[off+1 : off+5])), 5, nil
}

func mxfVideoTrack(path string, v []byte, base string) (*TrackMeta, error) {
	if len(v) != mxfVideoValueLen {
		return nil, model.New(model.CodeCorrupt, base+".value", -1,
			"video track value: want %d bytes, got %d", mxfVideoValueLen, len(v))
	}
	src := fmt.Sprintf("mxf:%s.value", base)
	t := &TrackMeta{File: path, Format: "mxf", Kind: KindVideo}
	t.TrackID = binary.BigEndian.Uint32(v[0:4])
	t.Timescale = binary.BigEndian.Uint32(v[4:8])
	t.Width = binary.BigEndian.Uint32(v[8:12])
	t.Height = binary.BigEndian.Uint32(v[12:16])
	t.Rotation = &Field[int32]{Value: int32(binary.BigEndian.Uint32(v[16:20])), Source: src + ".rotation"}
	t.Crop = &Field[Crop]{Source: src + ".crop", Value: Crop{
		Top:    binary.BigEndian.Uint32(v[20:24]),
		Left:   binary.BigEndian.Uint32(v[24:28]),
		Bottom: binary.BigEndian.Uint32(v[28:32]),
		Right:  binary.BigEndian.Uint32(v[32:36]),
	}}
	t.Timing = []SampleTiming{{
		Delta: binary.BigEndian.Uint32(v[36:40]),
		Count: binary.BigEndian.Uint32(v[40:44]),
	}}
	t.AddColor(Field[string]{Value: klvString(v[44:60]), Source: src + ".color"})
	return t, nil
}

func mxfAudioTrack(path string, v []byte, base string) (*TrackMeta, error) {
	if len(v) != mxfAudioValueLen {
		return nil, model.New(model.CodeCorrupt, base+".value", -1,
			"audio track value: want %d bytes, got %d", mxfAudioValueLen, len(v))
	}
	src := fmt.Sprintf("mxf:%s.value", base)
	rate := binary.BigEndian.Uint32(v[4:8])
	return &TrackMeta{
		File: path, Format: "mxf", Kind: KindAudio,
		TrackID:    binary.BigEndian.Uint32(v[0:4]),
		Timescale:  rate,
		SampleRate: &Field[uint32]{Value: rate, Source: src + ".sampleRate"},
		Layout:     &Field[string]{Value: klvString(v[8:24]), Source: src + ".layout"},
	}, nil
}

func mxfColorAlt(byID map[uint32]*TrackMeta, v []byte, base string) error {
	if len(v) != mxfColorValueLen {
		return model.New(model.CodeCorrupt, base+".value", -1,
			"color-alt value: want %d bytes, got %d", mxfColorValueLen, len(v))
	}
	id := binary.BigEndian.Uint32(v[0:4])
	t, ok := byID[id]
	if !ok {
		return model.New(model.CodeCorrupt, base+".value", -1, "color-alt for unknown track %d", id)
	}
	t.AddColor(Field[string]{Value: klvString(v[4:20]), Source: fmt.Sprintf("mxf:%s.value.color", base)})
	return nil
}

// klvString trims a NUL-padded fixed-size string field.
func klvString(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

var _ = io.EOF // keep io import if unused in future trims
