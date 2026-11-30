package model

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"

	mp4 "github.com/abema/go-mp4"
)

// rawBox is the kernel's own minimal box tree node. Keeping a raw tree means
// the demuxer controls depth, size and offset validation instead of trusting
// the container blindly.
type rawBox struct {
	Type       mp4.BoxType
	Offset     int64 // absolute offset of the box header in the file
	HeaderSize int64
	Size       int64 // whole box size including header
	Children   []*rawBox
}

func (b *rawBox) payloadOffset() int64 { return b.Offset + b.HeaderSize }
func (b *rawBox) end() int64           { return b.Offset + b.Size }

// containers are the box types whose payload holds child boxes.
var containers = map[string]bool{
	"moov": true, "trak": true, "mdia": true, "minf": true, "dinf": true,
	"stbl": true, "edts": true, "udta": true, "wave": true, "mvex": true,
	"moof": true, "traf": true, "mfra": true, "skip": true, "ilist": true,
}

// fullBoxContainers carry a 4-byte full-box header before their children
// (QuickTime/ISO 'meta').
var fullBoxContainers = map[string]bool{"meta": true}

// fullBoxContainers8 carry an 8-byte prefix (4-byte full-box header plus a
// 4-byte entry count) before their child boxes (stsd).
var fullBoxContainers8 = map[string]bool{"stsd": true}

// sampleEntryPrefix is the fixed (non-box) payload size of stsd sample entry
// types after which their child config boxes (avcC/esds) begin.
var sampleEntryPrefix = map[string]int64{
	"avc1": 78, "mp4v": 78, // visual sample entry
	"mp4a": 28, // v0 audio sample entry
}

// walkBoxes reads the box tree rooted at [start, end) with a bounded depth.
func walkBoxes(r io.ReadSeeker, start, end, depth int64) ([]*rawBox, error) {
	if depth > MaxBoxDepth {
		return nil, NewFault(CodeBoxTooDeep, StageDemux, start,
			"box nesting exceeds depth limit %d", MaxBoxDepth)
	}
	if end < start {
		return nil, NewFault(CodeBadBox, StageDemux, start, "negative box span")
	}
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return nil, NewFault(CodeIO, StageDemux, start, "seek: %v", err)
	}
	var out []*rawBox
	pos := start
	for pos < end {
		if end-pos < 8 {
			return nil, NewFault(CodeTruncatedBox, StageDemux, pos,
				"only %d trailing bytes, need an 8-byte box header", end-pos)
		}
		bi, err := mp4.ReadBoxInfo(r)
		if err != nil {
			return nil, NewFault(CodeTruncatedBox, StageDemux, pos,
				"unreadable box header: %v", err)
		}
		size := int64(bi.Size)
		hdr := int64(bi.HeaderSize)
		off := int64(bi.Offset)
		if size < hdr || off+size > end {
			return nil, NewFault(CodeTruncatedBox, StageDemux, off,
				"box %s size=%d overruns container end %d", bi.Type.String(), size, end)
		}
		if size > MaxBoxSize {
			return nil, NewFault(CodeFileTooLarge, StageDemux, off,
				"box %s size=%d exceeds limit", bi.Type.String(), size)
		}
		node := &rawBox{
			Type:       bi.Type,
			Offset:     off,
			HeaderSize: hdr,
			Size:       size,
		}
		typ := bi.Type.String()
		switch {
		case sampleEntryPrefix[typ] != 0:
			kids, err := walkBoxes(r, node.payloadOffset()+sampleEntryPrefix[typ], node.end(), depth+1)
			if err != nil {
				return nil, err
			}
			node.Children = kids
		case fullBoxContainers8[typ]:
			kids, err := walkBoxes(r, node.payloadOffset()+8, node.end(), depth+1)
			if err != nil {
				return nil, err
			}
			node.Children = kids
		case fullBoxContainers[typ]:
			kids, err := walkBoxes(r, node.payloadOffset()+4, node.end(), depth+1)
			if err != nil {
				return nil, err
			}
			node.Children = kids
		case containers[typ]:
			kids, err := walkBoxes(r, node.payloadOffset(), node.end(), depth+1)
			if err != nil {
				return nil, err
			}
			node.Children = kids
		}
		out = append(out, node)
		pos = node.end()
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return nil, NewFault(CodeIO, StageDemux, pos, "seek: %v", err)
		}
	}
	return out, nil
}

// findChild returns the first child with the given 4cc, or nil.
func findChild(b *rawBox, fourcc string) *rawBox {
	for _, c := range b.Children {
		if c.Type.String() == fourcc {
			return c
		}
	}
	return nil
}

// findPath walks a sequence of child types.
func findPath(root *rawBox, path ...string) *rawBox {
	cur := root
	for _, p := range path {
		if cur == nil {
			return nil
		}
		cur = findChild(cur, p)
	}
	return cur
}

// readLeaf unmarshals a full-box style leaf table box into dst using go-mp4.
func readLeaf(r io.ReadSeeker, b *rawBox, dst mp4.IBox) error {
	if b == nil {
		return nil
	}
	if _, err := r.Seek(b.payloadOffset(), io.SeekStart); err != nil {
		return NewFault(CodeIO, StageDemux, b.Offset, "seek leaf: %v", err)
	}
	if _, err := mp4.Unmarshal(r, uint64(b.Size-b.HeaderSize), dst, mp4.Context{}); err != nil {
		return NewFault(CodeBadBox, StageDemux, b.Offset,
			"invalid %s box: %v", b.Type.String(), err)
	}
	return nil
}

// Demux opens and parses an MP4/MOV file into canonical tracks. The file is
// opened read-only and never modified. Per-sample payload SHA-256 digests are
// computed while streaming the mdat.
func Demux(path string) ([]*Track, *SourceSummary, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, NewFault(CodeIO, StageRead, 0, "open source: %v", err)
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, nil, NewFault(CodeIO, StageRead, 0, "stat source: %v", err)
	}
	size := fi.Size()
	if size > MaxFileSize {
		return nil, nil, NewFault(CodeFileTooLarge, StageRead, size, "file too large: %d", size)
	}

	roots, err := walkBoxes(f, 0, size, 0)
	if err != nil {
		return nil, nil, err
	}
	var ftyp, mdat, moov *rawBox
	for _, b := range roots {
		switch b.Type.String() {
		case "ftyp":
			ftyp = b
		case "mdat":
			mdat = b
		case "moov":
			moov = b
		}
	}
	if ftyp == nil {
		return nil, nil, NewFault(CodeBadBox, StageDemux, 0, "missing ftyp box")
	}
	if moov == nil {
		return nil, nil, NewFault(CodeBadBox, StageDemux, size, "missing moov box")
	}

	traks := findChildren(moov, "trak")
	if len(traks) == 0 {
		return nil, nil, NewFault(CodeBadBox, StageDemux, moov.Offset, "moov has no trak")
	}
	if len(traks) > MaxTracks {
		return nil, nil, NewFault(CodeFileTooLarge, StageDemux, moov.Offset,
			"track count %d exceeds limit %d", len(traks), MaxTracks)
	}

	tracks := make([]*Track, 0, len(traks))
	for _, trak := range traks {
		t, err := parseTrack(f, trak, mdat, size)
		if err != nil {
			return nil, nil, err
		}
		tracks = append(tracks, t)
	}

	fileSHA, _, err := HashFile(f)
	if err != nil {
		return nil, nil, err
	}
	sum := BuildSourceSummary(fileSHA, size, tracks)
	return tracks, &sum, nil
}

func findChildren(b *rawBox, fourcc string) []*rawBox {
	var out []*rawBox
	for _, c := range b.Children {
		if c.Type.String() == fourcc {
			out = append(out, c)
		}
	}
	return out
}

// hashSample streams one sample's compressed bytes with the bounded buffer.
func hashSample(r io.ReadSeeker, offset, size int64) (string, error) {
	if size > MaxSampleSize {
		return "", NewFault(CodeFileTooLarge, StageDemux, offset,
			"sample size %d exceeds limit %d", size, MaxSampleSize)
	}
	if _, err := r.Seek(offset, io.SeekStart); err != nil {
		return "", NewFault(CodeIO, StageDemux, offset, "seek sample: %v", err)
	}
	h := sha256.New()
	if _, err := io.CopyBuffer(h, io.LimitReader(r, size), make([]byte, CopyBufSize)); err != nil {
		return "", NewFault(CodeIO, StageDemux, offset, "read sample: %v", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
