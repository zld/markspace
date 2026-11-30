package ingest

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Local key prefix for every self-generated MXF KLV triplet. Only keys with
// this prefix are accepted; anything else triggers resync.
var klvPrefix = [8]byte{0x06, 0x0e, 0x2b, 0x34, 0x01, 0x02, 0x11, 0x01}

// 16-byte ULs identifying the restricted KLV set we generate.
var (
	KeyMXFHeader    = [16]byte{0x06, 0x0e, 0x2b, 0x34, 0x01, 0x02, 0x11, 0x01, 0x0d, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01}
	KeyMXFTrack     = [16]byte{0x06, 0x0e, 0x2b, 0x34, 0x01, 0x02, 0x11, 0x01, 0x0d, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x02}
	KeyMXFItem      = [16]byte{0x06, 0x0e, 0x2b, 0x34, 0x01, 0x02, 0x11, 0x01, 0x0d, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x03}
	KeyMXFTransform = [16]byte{0x06, 0x0e, 0x2b, 0x34, 0x01, 0x02, 0x11, 0x01, 0x0d, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x04}
	KeyMXFCrop      = [16]byte{0x06, 0x0e, 0x2b, 0x34, 0x01, 0x02, 0x11, 0x01, 0x0d, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x05}
	KeyMXFColor     = [16]byte{0x06, 0x0e, 0x2b, 0x34, 0x01, 0x02, 0x11, 0x01, 0x0d, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x06}
)

// MXFResult holds everything recovered from one MXF byte stream.
type MXFResult struct {
	Meta   TrackMeta
	Items  []MediaItem
	Damage []Damage
}

// ParseMXF reads restricted KLV triplets. A bad triplet is recorded with its
// byte offset and parsing resumes at the next recognizable key.
func ParseMXF(data []byte) (*MXFResult, error) {
	if len(data) > MaxFileSize {
		return nil, NewError(CodeLengthOutOfRange, 0, "mxf file %d exceeds %d", len(data), MaxFileSize)
	}
	res := &MXFResult{}
	pos := 0
	for pos < len(data) {
		start := pos
		// Need 16 bytes of key + at least one BER byte.
		if len(data)-pos < 17 {
			res.Damage = append(res.Damage, Damage{CodeTruncated, int64(pos), "trailing bytes shorter than KLV header"})
			return res, nil
		}
		if !hasKLVPrefix(data[pos:]) {
			pos = res.resync(data, pos)
			continue
		}
		key := [16]byte{}
		copy(key[:], data[pos:pos+16])
		pos += 16
		length, n, err := decodeBER(data[pos:])
		if err != nil {
			res.Damage = append(res.Damage, Damage{CodeBadBER, int64(pos), err.Error()})
			pos = res.resync(data, pos)
			continue
		}
		pos += n
		if length > MaxKLVLength {
			res.Damage = append(res.Damage, Damage{CodeLengthOutOfRange, int64(start), fmt.Sprintf("klv length %d", length)})
			pos = res.resync(data, pos)
			continue
		}
		if int64(len(data)-pos) < length {
			res.Damage = append(res.Damage, Damage{CodeTruncated, int64(start), fmt.Sprintf("need %d value bytes, have %d", length, len(data)-pos)})
			return res, nil // truncated tail cannot be resynced reliably
		}
		value := data[pos : pos+int(length)]
		pos += int(length)
		if dmg := res.dispatch(key, value, int64(start)); dmg != nil {
			res.Damage = append(res.Damage, *dmg)
		}
	}
	return res, nil
}

// resync scans from pos for the next KLV prefix. When bytes are actually
// skipped a RESYNC_SKIP damage is recorded; landing directly on the next key
// adds nothing. Returns len(data) when no further key exists.
func (r *MXFResult) resync(data []byte, pos int) int {
	for i := pos; i+16 <= len(data); i++ {
		if hasKLVPrefix(data[i:]) {
			if i > pos {
				r.Damage = append(r.Damage, Damage{CodeResync, int64(pos),
					fmt.Sprintf("skipped %d bytes to offset %d", i-pos, i)})
			}
			return i
		}
	}
	if len(data) > pos {
		r.Damage = append(r.Damage, Damage{CodeResync, int64(pos),
			fmt.Sprintf("skipped %d trailing bytes", len(data)-pos)})
	}
	return len(data)
}

func (r *MXFResult) dispatch(key [16]byte, v []byte, offset int64) *Damage {
	switch key {
	case KeyMXFHeader:
		if len(v) < 12 {
			return &Damage{CodeTruncated, offset, "header payload short"}
		}
		r.Meta.Timescale = binary.BigEndian.Uint32(v[0:4])
		r.Meta.EpochTick = int64(binary.BigEndian.Uint64(v[4:12]))
	case KeyMXFTrack:
		if len(v) < 8 {
			return &Damage{CodeTruncated, offset, "track payload short"}
		}
		r.Meta.Width = int32(binary.BigEndian.Uint32(v[0:4]))
		r.Meta.Height = int32(binary.BigEndian.Uint32(v[4:8]))
	case KeyMXFItem:
		if len(v) != 24 {
			return &Damage{CodeTruncated, offset, fmt.Sprintf("item payload want 24 got %d", len(v))}
		}
		r.Items = append(r.Items, MediaItem{
			ItemID:        int32(binary.BigEndian.Uint32(v[0:4])),
			Source:        SourceMXF,
			Offset:        offset,
			Tick:          int64(binary.BigEndian.Uint64(v[4:12])),
			DurationTicks: int64(binary.BigEndian.Uint64(v[12:20])),
			InputBytes:    int64(binary.BigEndian.Uint32(v[20:24])),
		})
	case KeyMXFTransform:
		if len(v) != 4 {
			return &Damage{CodeTruncated, offset, "transform payload want 4"}
		}
		raw := int32(binary.BigEndian.Uint32(v))
		r.Meta.Transforms = append(r.Meta.Transforms, Transform{SourceMXF, raw, normalizeRotation(raw)})
	case KeyMXFCrop:
		if len(v) != 16 {
			return &Damage{CodeTruncated, offset, "crop payload want 16"}
		}
		raw := [4]int32{}
		for i := 0; i < 4; i++ {
			raw[i] = int32(binary.BigEndian.Uint32(v[i*4 : i*4+4]))
		}
		r.Meta.Crops = append(r.Meta.Crops, normalizeCrop(SourceMXF, raw, r.Meta.Width, r.Meta.Height))
	case KeyMXFColor:
		if len(v) != 7 {
			return &Damage{CodeTruncated, offset, "color payload want 7"}
		}
		r.Meta.Colors = append(r.Meta.Colors, ColorDesc{
			Source:    SourceMXF,
			Primaries: binary.BigEndian.Uint16(v[0:2]),
			Transfer:  binary.BigEndian.Uint16(v[2:4]),
			Matrix:    binary.BigEndian.Uint16(v[4:6]),
			FullRange: v[6] == 1,
		})
	default:
		return &Damage{CodeBadBER, offset, "unknown KLV key"}
	}
	return nil
}

func hasKLVPrefix(b []byte) bool {
	if len(b) < 8 {
		return false
	}
	for i := 0; i < 8; i++ {
		if b[i] != klvPrefix[i] {
			return false
		}
	}
	return true
}

// decodeBER parses an ASN.1-style BER length (short form or long form up to
// 8 content bytes). It rejects indefinite form and overlong encodings.
func decodeBER(b []byte) (int64, int, error) {
	if len(b) == 0 {
		return 0, 0, errors.New("empty BER length")
	}
	first := b[0]
	if first < 0x80 {
		return int64(first), 1, nil
	}
	if first == 0x80 {
		return 0, 0, errors.New("indefinite BER length not supported")
	}
	if first == 0xff {
		return 0, 0, errors.New("reserved BER length")
	}
	n := int(first & 0x7f)
	if n > 8 || n >= len(b) {
		return 0, 0, errors.New("BER long-form length out of range")
	}
	var v uint64
	for i := 1; i <= n; i++ {
		v = v<<8 | uint64(b[i])
	}
	if v > (1 << 62) {
		return 0, n + 1, errors.New("BER value too large")
	}
	return int64(v), n + 1, nil
}

// normalizeRotation folds arbitrary source rotation codes into 0/90/180/270.
func normalizeRotation(raw int32) int32 {
	d := raw % 360
	if d < 0 {
		d += 360
	}
	switch d {
	case 0, 90, 180, 270:
		return d
	default:
		// nearest quadrant for non-cardinal input; raw value is retained
		return ((d + 45) / 90 * 90) % 360
	}
}

// normalizeCrop maps a source-native crop tuple (left, top, right, bottom) into
// the unified x/y/width/height coordinate space.
func normalizeCrop(src Source, raw [4]int32, w, h int32) CropRect {
	x := raw[0]
	y := raw[1]
	width := raw[2] - raw[0]
	height := raw[3] - raw[1]
	if width < 0 || height < 0 {
		width, height = 0, 0
	}
	if w > 0 && x+width > w {
		width = w - x
	}
	if h > 0 && y+height > h {
		height = h - y
	}
	return CropRect{Source: src, Raw: raw, X: x, Y: y, Width: width, Height: height}
}

// EncodeBER is the inverse of decodeBER for the fixture generator.
func EncodeBER(length int64) []byte {
	if length < 0x80 {
		return []byte{byte(length)}
	}
	var body [8]byte
	n := 0
	for v := uint64(length); v > 0; v >>= 8 {
		body[7-n] = byte(v)
		n++
	}
	out := make([]byte, 0, n+1)
	out = append(out, 0x80|byte(n))
	out = append(out, body[8-n:]...)
	return out
}
