// Package probe reads MP4/MOV container structure, track metadata and
// sample tables. It validates structural limits and turns every
// malformed input into a fault.Error carrying the file path, track
// number and byte offset where the problem was detected.
package probe

import (
	"io"
	"os"

	"github.com/abema/go-mp4"

	"continuity/internal/fault"
)

// Hard limits protecting the kernel from pathological inputs.
const (
	MaxFileSize   int64 = 512 << 20 // 512 MiB per segment
	MaxTracks           = 16
	MaxSamples          = 1_000_000
	MaxSampleSize int64 = 32 << 20 // 32 MiB per sample
)

// Sample is one track sample with its decode timing and payload extent.
type Sample struct {
	Index       int   // 0-based within the track
	Size        int64 // payload bytes
	Delta       int64 // duration in track timescale
	DataOffset  int64 // absolute payload offset inside the file
	DecodeTime  int64 // cumulative decode time in track timescale
}

// Track describes a single trak box and its samples.
type Track struct {
	Index       int // 1-based, file order
	TrackID     uint32
	Handler     string // "vide" / "soun" / other
	Codec       string // "avc1" / "mp4a" / "unknown"
	Timescale   uint32
	Duration    uint64 // mdhd duration in track timescale
	MdhdOffset  int64
	Samples     []Sample
}

// File is the validated view of one MP4/MOV input.
type File struct {
	Path        string
	Size        int64
	Brand       string
	MovieScale  uint32
	MovieDur    uint64
	Tracks      []*Track
	// MdatOffset marks the first media data box payload start.
	MdatOffset  int64
	MdatSize    int64
}

// checkSize enforces the per-file size limit with a located error.
func checkSize(path string, size int64) *fault.Error {
	return fault.New(fault.CodeLimit,
		"file size %d exceeds limit %d", size, MaxFileSize)
}

// Open validates size limits and probes the given path. The returned
// File is fully materialized (samples included), so callers never touch
// the reader again.
func Open(path string) (*File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fault.WithPath(err, path)
	}
	if info.IsDir() {
		return nil, fault.New(fault.CodeArg, "path is a directory: %s", path)
	}
	if info.Size() > MaxFileSize {
		return nil, checkSize(path, info.Size())
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fault.WithPath(err, path)
	}
	defer f.Close()

	out, err := read(f, path, info.Size())
	if err != nil {
		return nil, fault.WithPath(err, path)
	}
	return out, nil
}

// Reader parses from an open reader; used by tests that keep fixtures
// in memory. The caller must provide the logical size.
func Reader(r io.ReadSeeker, logicalSize int64, path string) (*File, error) {
	out, err := read(r, path, logicalSize)
	if err != nil {
		return nil, fault.WithPath(err, path)
	}
	return out, nil
}

func read(r io.ReadSeeker, path string, size int64) (*File, error) {
	out := &File{Path: path, Size: size, MdatOffset: -1}

	root, err := mp4.ExtractBoxes(r, nil, []mp4.BoxPath{
		{mp4.BoxTypeFtyp()},
		{mp4.BoxTypeMoov()},
		{mp4.BoxTypeMdat()},
	})
	if err != nil {
		return nil, fault.New(fault.CodeBadContainer, "top-level box scan failed: %v", err)
	}
	var moovInfo *mp4.BoxInfo
	var ftypInfo *mp4.BoxInfo
	for _, bi := range root {
		switch bi.Type {
		case mp4.BoxTypeFtyp():
			ftypInfo = bi
		case mp4.BoxTypeMoov():
			moovInfo = bi
		case mp4.BoxTypeMdat():
			if out.MdatOffset < 0 {
				out.MdatOffset = int64(bi.Offset + bi.HeaderSize)
				out.MdatSize = int64(bi.Size - bi.HeaderSize)
			}
		}
	}
	if ftypInfo != nil {
		if brand, perr := readFtyp(r, ftypInfo); perr == nil {
			out.Brand = brand
		}
	}
	if moovInfo == nil {
		return nil, fault.New(fault.CodeBadContainer, "moov box not found")
	}
	if err := readMovie(r, moovInfo, out); err != nil {
		return nil, err
	}
	if err := out.VerifyPayloadBounds(); err != nil {
		return nil, err
	}
	return out, nil
}

func readFtyp(r io.ReadSeeker, bi *mp4.BoxInfo) (string, error) {
	if _, err := bi.SeekToPayload(r); err != nil {
		return "", err
	}
	brand := make([]byte, 4)
	if _, err := io.ReadFull(r, brand); err != nil {
		return "", err
	}
	return string(brand), nil
}
