package internal

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"

	"github.com/abema/go-mp4"
)

// BoxHeader is the boundary information of one ISOBMFF box, derived without
// trusting any payload and without reading past the declared size.
type BoxHeader struct {
	Type       string
	Offset     int64
	Size       uint64
	HeaderSize uint64
}

// PayloadOffset returns the first payload byte of the box.
func (b BoxHeader) PayloadOffset() int64 { return b.Offset + int64(b.HeaderSize) }

// End returns the offset immediately after the box.
func (b BoxHeader) End() int64 { return b.Offset + int64(b.Size) }

// InitMeta holds the fields the recovery/scan layers need from an init segment.
type InitMeta struct {
	Timescale uint32 `json:"timescale"`
	TrackID   uint32 `json:"track_id"`
}

// SegmentMeta holds the scan-relevant fields of one media segment.
type SegmentMeta struct {
	Moof        BoxHeader `json:"moof"`
	Mdat        BoxHeader `json:"mdat"`
	Sequence    uint32    `json:"sequence"`
	TfdtRaw     uint64    `json:"tfdt_raw"`
	TfdtBytes   int       `json:"tfdt_bytes"`
	HasTfdt     bool      `json:"has_tfdt"`
	TrackID     uint32    `json:"track_id"`
	MdatPayload Interval  `json:"mdat_payload"`
}

// ParsedFile is the result of parsing one init or media file.
type ParsedFile struct {
	File    string
	Size    int64
	Init    *InitMeta
	Segment *SegmentMeta
	Boxes   []BoxHeader
}

// WalkBoxes performs a trusted-boundary pre-scan of the top-level boxes. It
// never reads past a declared size: any box that reaches beyond EOF, or any
// incomplete header, is reported with the offending header's offset.
func WalkBoxes(data []byte) ([]BoxHeader, error) {
	var boxes []BoxHeader
	pos := int64(0)
	n := int64(len(data))
	for pos < n {
		if n-pos < 8 {
			return boxes, NewTraceError(ErrTruncatedBox,
				"incomplete 8-byte box header", WithOffset(pos))
		}
		size32 := binary.BigEndian.Uint32(data[pos : pos+4])
		typ := string(data[pos+4 : pos+8])
		hdr := BoxHeader{Type: typ, Offset: pos, HeaderSize: 8}
		switch size32 {
		case 0: // box extends to EOF
			hdr.Size = uint64(n - pos)
		case 1: // 64-bit largesize
			if n-pos < 16 {
				return boxes, NewTraceError(ErrTruncatedBox,
					"incomplete 64-bit box header", WithOffset(pos))
			}
			hdr.HeaderSize = 16
			hdr.Size = binary.BigEndian.Uint64(data[pos+8 : pos+16])
		default:
			hdr.Size = uint64(size32)
		}
		if hdr.Size < hdr.HeaderSize {
			return boxes, NewTraceError(ErrTruncatedBox,
				fmt.Sprintf("box %s size %d smaller than header", typ, hdr.Size),
				WithOffset(pos))
		}
		end := pos + int64(hdr.Size)
		if end > n {
			return boxes, NewTraceError(ErrTruncatedBox,
				fmt.Sprintf("box %s declares %d bytes but only %d remain",
					typ, hdr.Size, n-pos),
				WithOffset(pos))
		}
		boxes = append(boxes, hdr)
		pos = end
	}
	return boxes, nil
}

// findBox returns the first top-level header of the given type.
func findBox(boxes []BoxHeader, typ string) (BoxHeader, bool) {
	for _, b := range boxes {
		if b.Type == typ {
			return b, true
		}
	}
	return BoxHeader{}, false
}

// ParseFile validates boundaries via WalkBoxes and then uses go-mp4 to parse
// the required fields of an init or media segment. Truncation is caught by the
// pre-scan first, so go-mp4 is never asked to read out of bounds.
func ParseFile(file string, data []byte) (*ParsedFile, error) {
	boxes, err := WalkBoxes(data)
	if err != nil {
		return nil, err
	}
	if len(boxes) == 0 {
		return nil, NewTraceError(ErrMissingBox, "file contains no boxes",
			WithFile(file), WithOffset(0))
	}
	pf := &ParsedFile{File: file, Size: int64(len(data)), Boxes: boxes}
	// Init segments start with ftyp; CMAF media segments start with styp. Both
	// are valid file-type boxes; their absence means the input is not fMP4.
	if _, ok := findBox(boxes, "ftyp"); !ok {
		if _, ok := findBox(boxes, "styp"); !ok {
			return nil, NewTraceError(ErrMissingBox,
				"required ftyp/styp box absent", WithFile(file), WithOffset(0))
		}
	}
	if moof, ok := findBox(boxes, "moof"); ok {
		seg, perr := parseMediaFields(file, data, boxes, moof)
		if perr != nil {
			return nil, perr
		}
		pf.Segment = seg
		return pf, nil
	}
	if _, ok := findBox(boxes, "moov"); !ok {
		return nil, NewTraceError(ErrMissingBox,
			"file is neither init (moov) nor media (moof)", WithFile(file))
	}
	init, perr := parseInitFields(file, data)
	if perr != nil {
		return nil, perr
	}
	pf.Init = init
	return pf, nil
}

// extract runs go-mp4's structural reader over the whole file and invokes
// visit for every wanted leaf box. Container boxes must be expanded
// explicitly: go-mp4 only descends when the handler calls Expand.
func extract(data []byte, visit func(info mp4.BoxInfo, box mp4.IBox)) error {
	containers := map[string]bool{
		"moov": true, "trak": true, "mdia": true, "minf": true,
		"stbl": true, "moof": true, "traf": true, "mvex": true,
	}
	wanted := map[string]bool{
		"mvhd": true, "mdhd": true, "trex": true,
		"mfhd": true, "tfhd": true, "tfdt": true,
	}
	_, err := mp4.ReadBoxStructure(bytes.NewReader(data), func(h *mp4.ReadHandle) (any, error) {
		typ := h.BoxInfo.Type.String()
		if containers[typ] {
			if _, eerr := h.Expand(); eerr != nil {
				return nil, eerr
			}
			return nil, nil
		}
		if wanted[typ] {
			box, _, rerr := h.ReadPayload()
			if rerr != nil {
				return nil, rerr
			}
			visit(h.BoxInfo, box)
		}
		return nil, nil
	})
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return NewTraceError(ErrTruncatedBox, "go-mp4 hit EOF: "+err.Error())
	}
	return err
}
