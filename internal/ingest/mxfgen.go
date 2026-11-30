package ingest

import (
	"encoding/binary"
	"os"
	"path/filepath"
)

// MXFVideoSpec describes one video track of a generated MXF sample.
type MXFVideoSpec struct {
	TrackID   uint32
	Timescale uint32
	Width     uint32
	Height    uint32
	Rotation  int32
	Crop      Crop
	Color     string
	ColorAlt  string // secondary color source; conflicts are preserved
	Delta     uint32
	Count     uint32
}

// MXFAudioSpec describes one audio track of a generated MXF sample.
type MXFAudioSpec struct {
	TrackID    uint32
	SampleRate uint32
	Layout     string
}

// MXFSpec describes a generated MXF sample. Corrupt selects a corruption
// mode: "mxf-klv-length" declares the final KLV longer than the file.
type MXFSpec struct {
	Video   []MXFVideoSpec
	Audio   []MXFAudioSpec
	Corrupt string
}

// WriteMXF generates a self-contained MXF subset sample at path.
func WriteMXF(path string, spec MXFSpec) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var buf []byte
	put := func(key, value []byte) {
		buf = append(buf, key...)
		buf = append(buf, 0x83, 0, 0, 0, 0)
		binary.BigEndian.PutUint32(buf[len(buf)-4:], uint32(len(value)))
		buf = append(buf, value...)
	}
	put(mxfKeyPartition, []byte{0x4D, 0x50, 0x41, 0x43}) // "MPAC" partition marker
	for _, v := range spec.Video {
		val := make([]byte, mxfVideoValueLen)
		binary.BigEndian.PutUint32(val[0:4], v.TrackID)
		binary.BigEndian.PutUint32(val[4:8], v.Timescale)
		binary.BigEndian.PutUint32(val[8:12], v.Width)
		binary.BigEndian.PutUint32(val[12:16], v.Height)
		binary.BigEndian.PutUint32(val[16:20], uint32(v.Rotation))
		binary.BigEndian.PutUint32(val[20:24], v.Crop.Top)
		binary.BigEndian.PutUint32(val[24:28], v.Crop.Left)
		binary.BigEndian.PutUint32(val[28:32], v.Crop.Bottom)
		binary.BigEndian.PutUint32(val[32:36], v.Crop.Right)
		binary.BigEndian.PutUint32(val[36:40], v.Delta)
		binary.BigEndian.PutUint32(val[40:44], v.Count)
		copy(val[44:60], v.Color)
		put(mxfKeyVideo, val)
		if v.ColorAlt != "" {
			alt := make([]byte, mxfColorValueLen)
			binary.BigEndian.PutUint32(alt[0:4], v.TrackID)
			copy(alt[4:20], v.ColorAlt)
			put(mxfKeyColorAlt, alt)
		}
	}
	for _, a := range spec.Audio {
		val := make([]byte, mxfAudioValueLen)
		binary.BigEndian.PutUint32(val[0:4], a.TrackID)
		binary.BigEndian.PutUint32(val[4:8], a.SampleRate)
		copy(val[8:24], a.Layout)
		put(mxfKeyAudio, val)
	}
	if spec.Corrupt == "mxf-klv-length" {
		// Final KLV declares a value longer than the remaining file.
		buf = append(buf, mxfKeyColorAlt...)
		buf = append(buf, 0x83, 0, 0, 0, 0)
		binary.BigEndian.PutUint32(buf[len(buf)-4:], 4096)
		buf = append(buf, 0xDE, 0xAD)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".mxfgen-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(buf); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
