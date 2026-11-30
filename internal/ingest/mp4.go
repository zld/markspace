package ingest

import (
	"bytes"
	"encoding/binary"
	"fmt"

	mp4 "github.com/abema/go-mp4"
)

// MP4Result is everything recovered from one self-generated MP4 stream.
type MP4Result struct {
	Meta   TrackMeta
	Items  []MediaItem
	Damage []Damage
}

// boxHeader is the validated 8/16-byte ISO BMFF header.
type boxHeader struct {
	typ        [4]byte
	size       int64 // total box size including header
	headerSize int64
	offset     int64
}

// knownContainerBoxes are boxes whose payload holds child boxes. We also
// always descend into trak/mdia/minf/stbl so unknown levels stay traversable.
var knownContainerBoxes = map[string]bool{
	"moov": true, "trak": true, "mdia": true, "minf": true,
	"stbl": true, "udta": true, "edts": true, "dinf": true,
}

// ParseMP4 walks the box hierarchy with its own bounded scanner so that a
// damaged box can be skipped. go-mp4 unmarshals the handful of known box
// payloads we need (tkhd/mdhd/colr); custom boxes are read raw.
func ParseMP4(data []byte) (*MP4Result, error) {
	if len(data) > MaxFileSize {
		return nil, NewError(CodeLengthOutOfRange, 0, "mp4 file %d exceeds %d", len(data), MaxFileSize)
	}
	res := &MP4Result{}
	res.scan(data, 0, int64(len(data)), 0)
	return res, nil
}

// scan parses sibling boxes in data[start:end] at the given depth.
func (r *MP4Result) scan(data []byte, start, end int64, depth int) {
	pos := start
	for pos < end {
		hdr, err := readBoxHeader(data, pos, end)
		if err != nil {
			// Header itself is unreadable: try to resync to a printable type.
			next := r.resync(data, pos, end)
			if next <= pos {
				return
			}
			pos = next
			continue
		}
		payloadOff := pos + hdr.headerSize
		payloadEnd := pos + hdr.size
		if hdr.size > MaxBoxLength {
			r.Damage = append(r.Damage, Damage{CodeLengthOutOfRange, pos,
				fmt.Sprintf("box %q size %d exceeds limit", hdr.typ, hdr.size)})
			pos = r.resync(data, payloadOff, end)
			continue
		}
		if payloadEnd > end {
			r.Damage = append(r.Damage, Damage{CodeTruncated, pos,
				fmt.Sprintf("box %q size %d exceeds container end %d", hdr.typ, hdr.size, end)})
			return // cannot trust sibling offsets after an overrun
		}
		r.handleBox(data, hdr, payloadOff, payloadEnd, depth)
		pos = payloadEnd
	}
}

// readBoxHeader validates an ISO BMFF header within the container bounds.
func readBoxHeader(data []byte, pos, end int64) (boxHeader, error) {
	if end-pos < 8 {
		return boxHeader{}, NewError(CodeTruncated, pos, "fewer than 8 header bytes")
	}
	size := int64(binary.BigEndian.Uint32(data[pos : pos+4]))
	var hdr boxHeader
	copy(hdr.typ[:], data[pos+4:pos+8])
	hdr.offset = pos
	hdr.headerSize = 8
	switch {
	case size == 1:
		if end-pos < 16 {
			return boxHeader{}, NewError(CodeTruncated, pos, "missing largesize")
		}
		large := int64(binary.BigEndian.Uint64(data[pos+8 : pos+16]))
		if large < 16 {
			return boxHeader{}, NewError(CodeLengthOutOfRange, pos, "largesize %d smaller than header", large)
		}
		hdr.size = large
		hdr.headerSize = 16
	case size == 0:
		hdr.size = end - pos // box extends to container end
	default:
		if size < 8 {
			return boxHeader{}, NewError(CodeLengthOutOfRange, pos, "size %d smaller than header", size)
		}
		hdr.size = size
	}
	if !printable(hdr.typ) {
		return hdr, NewError(CodeBadBoxType, pos, "type %q not printable", hdr.typ)
	}
	return hdr, nil
}

func (r *MP4Result) handleBox(data []byte, hdr boxHeader, pOff, pEnd int64, depth int) {
	typ := string(hdr.typ[:])
	payload := data[pOff:pEnd]
	switch typ {
	case "tkhd":
		if dmg := r.parseTkhd(payload, hdr.offset); dmg != nil {
			r.Damage = append(r.Damage, *dmg)
		}
	case "mdhd":
		if dmg := r.parseMdhd(payload, hdr.offset); dmg != nil {
			r.Damage = append(r.Damage, *dmg)
		}
	case "colr":
		if dmg := r.parseColr(payload, hdr.offset); dmg != nil {
			r.Damage = append(r.Damage, *dmg)
		}
	case "clap":
		if dmg := r.parseClap(payload, hdr.offset); dmg != nil {
			r.Damage = append(r.Damage, *dmg)
		}
	case "mtim": // custom timeline item box (see fixture writer)
		if dmg := r.parseItem(payload, hdr.offset); dmg != nil {
			r.Damage = append(r.Damage, *dmg)
		}
	case "mtrt": // custom raw rotation descriptor
		if len(payload) < 4 {
			r.Damage = append(r.Damage, Damage{CodeTruncated, hdr.offset, "mtrt short"})
			return
		}
		raw := int32(binary.BigEndian.Uint32(payload[:4]))
		r.Meta.Transforms = append(r.Meta.Transforms, Transform{SourceMP4, raw, normalizeRotation(raw)})
	}
	if knownContainerBoxes[typ] && depth < 16 {
		r.scan(data, pOff, pEnd, depth+1)
	}
}

// unmarshalKnown delegates payload parsing to go-mp4 for standard boxes.
func unmarshalKnown(payload []byte, typ mp4.BoxType, dst mp4.IBox) error {
	_, err := mp4.Unmarshal(bytes.NewReader(payload), uint64(len(payload)), dst, mp4.Context{})
	return err
}

func (r *MP4Result) parseTkhd(payload []byte, offset int64) *Damage {
	tkhd := &mp4.Tkhd{}
	if err := unmarshalKnown(payload, mp4.BoxTypeTkhd(), tkhd); err != nil {
		return &Damage{CodeBadBoxType, offset, "tkhd unmarshal: " + err.Error()}
	}
	r.Meta.Width = int32(tkhd.Width >> 16)
	r.Meta.Height = int32(tkhd.Height >> 16)
	// Matrix rotation: a=cos, b=sin in 16.16 fixed point.
	raw := int32(tkhd.Matrix[1]) // b coefficient
	r.Meta.Transforms = append(r.Meta.Transforms,
		Transform{SourceMP4, raw, matrixRotation(tkhd.Matrix)})
	return nil
}

func (r *MP4Result) parseMdhd(payload []byte, offset int64) *Damage {
	mdhd := &mp4.Mdhd{}
	if err := unmarshalKnown(payload, mp4.BoxTypeMdhd(), mdhd); err != nil {
		return &Damage{CodeBadBoxType, offset, "mdhd unmarshal: " + err.Error()}
	}
	r.Meta.Timescale = mdhd.Timescale
	return nil
}

func (r *MP4Result) parseColr(payload []byte, offset int64) *Damage {
	colr := &mp4.Colr{}
	if err := unmarshalKnown(payload, mp4.BoxTypeColr(), colr); err != nil {
		return &Damage{CodeBadBoxType, offset, "colr unmarshal: " + err.Error()}
	}
	r.Meta.Colors = append(r.Meta.Colors, ColorDesc{
		Source:    SourceMP4,
		Primaries: colr.ColourPrimaries,
		Transfer:  colr.TransferCharacteristics,
		Matrix:    colr.MatrixCoefficients,
		FullRange: colr.FullRangeFlag,
	})
	return nil
}

// parseClap reads the clean aperture box: four 32-bit clean values followed by
// four 32-bit fraction denominators. We keep the clean tuple as raw MP4 data.
func (r *MP4Result) parseClap(payload []byte, offset int64) *Damage {
	if len(payload) < 16 {
		return &Damage{CodeTruncated, offset, "clap want 16 clean values"}
	}
	raw := [4]int32{}
	for i := 0; i < 4; i++ {
		raw[i] = int32(binary.BigEndian.Uint32(payload[i*4 : i*4+4]))
	}
	r.Meta.Crops = append(r.Meta.Crops, normalizeCrop(SourceMP4, raw, r.Meta.Width, r.Meta.Height))
	return nil
}

// parseItem reads our custom mtim payload:
// itemID u32 | tick u64 | duration u64 | inputBytes u32 (24 bytes).
func (r *MP4Result) parseItem(payload []byte, offset int64) *Damage {
	if len(payload) != 24 {
		return &Damage{CodeTruncated, offset, fmt.Sprintf("mtim want 24 got %d", len(payload))}
	}
	r.Items = append(r.Items, MediaItem{
		ItemID:        int32(binary.BigEndian.Uint32(payload[0:4])),
		Source:        SourceMP4,
		Offset:        offset,
		Tick:          int64(binary.BigEndian.Uint64(payload[4:12])),
		DurationTicks: int64(binary.BigEndian.Uint64(payload[12:20])),
		InputBytes:    int64(binary.BigEndian.Uint32(payload[20:24])),
	})
	return nil
}

// resync looks for the next position where an 8-byte box header starts with a
// printable 4-character type and a plausible size inside the container.
func (r *MP4Result) resync(data []byte, pos, end int64) int64 {
	for i := pos + 1; i+8 <= end; i++ {
		var typ [4]byte
		copy(typ[:], data[i+4:i+8])
		if !printable(typ) {
			continue
		}
		size := int64(binary.BigEndian.Uint32(data[i : i+4]))
		if (size == 1 && i+16 <= end) || (size >= 8 && i+size <= end) {
			r.Damage = append(r.Damage, Damage{CodeResync, pos,
				fmt.Sprintf("skipped %d bytes to box %q at %d", i-pos, typ, i)})
			return i
		}
	}
	r.Damage = append(r.Damage, Damage{CodeResync, pos,
		fmt.Sprintf("skipped %d trailing bytes", end-pos)})
	return end
}

func printable(typ [4]byte) bool {
	for _, b := range typ {
		if b < 0x20 || b > 0x7e {
			return false
		}
	}
	return true
}

// matrixRotation extracts cardinal rotation from an ISO BMFF 3x3 matrix. The
// matrix stores cos/sin as 16.16 fixed point (0x10000 == 1.0).
func matrixRotation(m [9]int32) int32 {
	const one = 0x10000
	b := m[1]
	switch b {
	case one:
		return 90
	case -one:
		return 270
	}
	if m[0] == -one {
		return 180
	}
	return normalizeRotation(b / one * 90)
}
