package demux

import (
	"encoding/binary"

	"mediarc/internal/media"
)

// rawBox is one parsed box header. Payload holds the in-memory box bytes for
// small metadata boxes; for mdat the payload is nil and data stays on disk.
type rawBox struct {
	Type       string
	Offset     int64 // absolute file offset of the box header
	HeaderSize int64
	Size       int64 // total box size including header
	Children   []rawBox
	payload    []byte // non-nil only when fully materialised
}

// PayloadRange returns the half-open byte range of the box payload.
func (b rawBox) PayloadRange() media.ByteRange {
	return media.ByteRange{Start: b.Offset + b.HeaderSize, End: b.Offset + b.Size}
}

func (b rawBox) payloadOffset() int64 { return b.Offset + b.HeaderSize }

// boxScanner walks the ISO-BMFF box structure directly from bytes. It is
// deliberately independent of go-mp4's registry so truncated or unknown boxes
// still produce a precise file-offset error instead of a generic failure.
type boxScanner struct {
	data   []byte
	cursor int64
}

// readBoxes parses a contiguous run of boxes spanning [start,limit).
func (s *boxScanner) readBoxes(start, limit int64) ([]rawBox, error) {
	var out []rawBox
	pos := start
	for pos < limit {
		if limit-pos < 8 {
			return nil, media.NewErrorAt(media.StageParse, media.CodeTruncatedBox, 0, pos,
				"fewer than 8 bytes remain for box header")
		}
		hdr := binary.BigEndian.Uint32(s.data[pos:])
		typeStr := string(s.data[pos+4 : pos+8])
		size := int64(hdr)
		header := int64(8)
		switch hdr {
		case 0:
			size = limit - pos // box extends to end of enclosing scope
		case 1: // 64-bit largesize
			if limit-pos < 16 {
				return nil, media.NewErrorAt(media.StageParse, media.CodeTruncatedBox, 0, pos,
					"64-bit box header truncated")
			}
			large := binary.BigEndian.Uint64(s.data[pos+8:])
			if large > uint64(limit-pos) || large < 16 {
				return nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, 0, pos,
					"invalid largesize")
			}
			size = int64(large)
			header = 16
		}
		if size < header || pos+size > limit {
			return nil, media.NewErrorAt(media.StageParse, media.CodeTruncatedBox, 0, pos,
				"box "+typeStr+" size "+itoa64(size)+" exceeds enclosing "+itoa64(limit-pos))
		}
		box := rawBox{Type: typeStr, Offset: pos, HeaderSize: header, Size: size}
		if containerBoxes[typeStr] && !leafContainerBoxes[typeStr] {
			childStart := pos + header
			// meta/full-box containers carry a 4-byte FullBox header before children.
			if typeStr == "meta" {
				childStart += 4
			}
			kids, err := s.readBoxes(childStart, pos+size)
			if err != nil {
				return nil, err
			}
			box.Children = kids
		}
		out = append(out, box)
		pos += size
	}
	return out, nil
}

// containerBoxes lists box types whose payload is a sequence of child boxes.
var containerBoxes = map[string]bool{
	"moov": true, "trak": true, "mdia": true, "minf": true, "dinf": true,
	"stbl": true, "udta": true, "edts": true, "mvex": true, "moof": true,
	"traf": true, "mfra": true, "skip": true, "iref": true, "iprp": true,
	"ipco": true, "meta": true, "meco": true, "mere": true,
}

// leafContainerBoxes are structurally container-like but their children are
// sample entries / entries, not generic boxes, so the generic scanner must not
// recurse into them. Their payloads are decoded explicitly via go-mp4.
var leafContainerBoxes = map[string]bool{
	"stsd": true,
}

// findFirst returns the first child box of the given type, or nil.
func findFirst(boxes []rawBox, typ string) *rawBox {
	for i := range boxes {
		if boxes[i].Type == typ {
			return &boxes[i]
		}
	}
	return nil
}

// findPath resolves a sequence of nested box types.
func findPath(boxes []rawBox, path ...string) *rawBox {
	cur := boxes
	var last *rawBox
	for _, p := range path {
		b := findFirst(cur, p)
		if b == nil {
			return nil
		}
		last = b
		cur = b.Children
	}
	return last
}

// materialise copies a box payload out of the source buffer.
func (s *boxScanner) materialise(b rawBox) []byte {
	r := b.PayloadRange()
	return append([]byte(nil), s.data[r.Start:r.End]...)
}

// readSeekAt copies n bytes at an absolute offset, bounds-checked.
func (s *boxScanner) readAt(off, n int64) ([]byte, error) {
	if off < 0 || n < 0 || off+n > int64(len(s.data)) {
		return nil, media.NewErrorAt(media.StageParse, media.CodeBadOffset, 0, off,
			"read of "+itoa64(n)+" bytes outside file (size "+itoa64(int64(len(s.data)))+")")
	}
	return s.data[off : off+n], nil
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	var u uint64
	if neg {
		u = uint64(-v)
	} else {
		u = uint64(v)
	}
	var buf [20]byte
	i := len(buf)
	for u > 0 {
		i--
		buf[i] = byte('0' + u%10)
		u /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
