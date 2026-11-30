// Package codec parses raw elementary streams into units with byte-exact
// boundaries.
//
// Boundaries matter to every downstream artifact: a segment cut or keyframe
// index entry that starts in the middle of a unit makes packs misalign. The
// parser therefore records the absolute offset of each unit and of each
// header, and every rejection names the first offending byte.
package codec

import (
	"fmt"
	"sort"

	"media-check/internal/fault"
)

// Kind is a supported video codec.
type Kind uint8

const (
	H264 Kind = iota
	H265
	AV1
)

// Limit caps parsing work. Zero fields take DefaultLimits.
type Limit struct {
	MaxBytes int64
	MaxUnits int
}

// DefaultLimits bound untrusted inputs.
var DefaultLimits = Limit{MaxBytes: 256 << 20, MaxUnits: 1 << 20}

func (l Limit) normalized() Limit {
	if l.MaxBytes <= 0 {
		l.MaxBytes = DefaultLimits.MaxBytes
	}
	if l.MaxUnits <= 0 {
		l.MaxUnits = DefaultLimits.MaxUnits
	}
	return l
}

// ParseKind maps a CLI codec name to a Kind.
func ParseKind(s string) (Kind, error) {
	switch s {
	case "h264", "avc":
		return H264, nil
	case "h265", "hevc":
		return H265, nil
	case "av1":
		return AV1, nil
	}
	return 0, fault.New(fault.CodeCodecUnsupported, fault.OffsetUnknown, "codec %q", s)
}

func (k Kind) String() string {
	switch k {
	case H264:
		return "h264"
	case H265:
		return "h265"
	case AV1:
		return "av1"
	}
	return fmt.Sprintf("codec(%d)", uint8(k))
}

// UnitType classifies a stream unit by its role.
type UnitType uint8

const (
	UnitOther UnitType = iota
	UnitParamSet
	UnitKeyframe
	UnitDelta
)

func (t UnitType) String() string {
	switch t {
	case UnitParamSet:
		return "param-set"
	case UnitKeyframe:
		return "keyframe"
	case UnitDelta:
		return "delta"
	}
	return "other"
}

// Unit is one NAL unit or AV1 OBU with absolute byte bounds.
type Unit struct {
	Index      int
	Type       UnitType
	Offset     int64 // first byte of the unit, including start code for Annex B
	Size       int64 // total bytes from Offset to the next unit
	HeaderSize int64 // start-code prefix (Annex B) or OBU header bytes
	Code       uint8 // NAL unit type or OBU type
	Keyframe   bool
	ParamSet   bool
}

// End returns the exclusive end offset.
func (u Unit) End() int64 { return u.Offset + u.Size }

// Stream is the parsed result.
type Stream struct {
	Codec Kind
	Size  int64
	Units []Unit
	// SeqHeader is the raw AV1 sequence header OBU (with header), if present.
	SeqHeader []byte
}

// Keyframes returns units that begin an independently decodable picture.
func (s *Stream) Keyframes() []Unit {
	out := make([]Unit, 0, len(s.Units))
	for _, u := range s.Units {
		if u.Keyframe {
			out = append(out, u)
		}
	}
	return out
}

// UnitAt finds the unit whose byte range exactly equals [offset, offset+size).
func (s *Stream) UnitAt(offset, size int64) (Unit, bool) {
	i := sort.Search(len(s.Units), func(i int) bool { return s.Units[i].Offset >= offset })
	if i < len(s.Units) && s.Units[i].Offset == offset && s.Units[i].Size == size {
		return s.Units[i], true
	}
	return Unit{}, false
}

// ContainingUnit finds the unit that owns offset. It is used to attribute a
// corrupt byte to the unit that covers it.
func (s *Stream) ContainingUnit(offset int64) (Unit, bool) {
	if offset < 0 || offset >= s.Size {
		return Unit{}, false
	}
	i := sort.Search(len(s.Units), func(i int) bool { return s.Units[i].End() > offset })
	if i < len(s.Units) && s.Units[i].Offset <= offset {
		return s.Units[i], true
	}
	return Unit{}, false
}

// Parse validates data and returns its unit boundaries.
func Parse(data []byte, kind Kind, limit Limit) (*Stream, error) {
	limit = limit.normalized()
	if int64(len(data)) > limit.MaxBytes {
		return nil, fault.New(fault.CodeStreamOversize, limit.MaxBytes,
			"input is %d bytes, limit is %d; first byte past the limit is at %d",
			len(data), limit.MaxBytes, limit.MaxBytes)
	}
	if len(data) == 0 {
		return nil, fault.New(fault.CodeStreamEmpty, 0, "empty elementary stream")
	}
	switch kind {
	case H264, H265:
		return parseAnnexB(data, kind, limit)
	case AV1:
		return parseOBU(data, kind, limit)
	}
	return nil, fault.New(fault.CodeCodecUnsupported, fault.OffsetUnknown, "codec %v", kind)
}

type startCode struct {
	offset int
	length int // 3 or 4
}

// findStartCodes scans for Annex B start codes. A four-byte code wins over the
// three-byte code that shares its trailing zero.
func findStartCodes(data []byte) []startCode {
	var out []startCode
	for i := 0; i+3 <= len(data); {
		if data[i] != 0 || data[i+1] != 0 {
			i++
			continue
		}
		if data[i+2] == 1 {
			out = append(out, startCode{offset: i, length: 3})
			i += 3
			continue
		}
		if data[i+2] == 0 && i+3 < len(data) && data[i+3] == 1 {
			out = append(out, startCode{offset: i, length: 4})
			i += 4
			continue
		}
		i++
	}
	return out
}

func parseAnnexB(data []byte, kind Kind, limit Limit) (*Stream, error) {
	starts := findStartCodes(data)
	if len(starts) == 0 {
		return nil, fault.New(fault.CodeStreamBadHeader, 0, "no Annex B start code")
	}
	// Leading zeros are permitted padding; anything else is a bad header.
	for i := 0; i < starts[0].offset; i++ {
		if data[i] != 0 {
			return nil, fault.New(fault.CodeStreamBadHeader, int64(i),
				"garbage before first start code")
		}
	}
	if len(starts) > limit.MaxUnits {
		return nil, fault.New(fault.CodeStreamOversize, int64(starts[limit.MaxUnits].offset),
			"%d units exceed limit %d", len(starts), limit.MaxUnits)
	}
	st := &Stream{Codec: kind, Size: int64(len(data))}
	for i, sc := range starts {
		payload := sc.offset + sc.length
		end := len(data)
		if i+1 < len(starts) {
			end = starts[i+1].offset
		}
		if payload >= end {
			return nil, fault.New(fault.CodeStreamTruncated, int64(sc.offset),
				"unit %d has no payload", i)
		}
		minHeader := int64(1)
		if kind == H265 {
			minHeader = 2
		}
		if int64(end-payload) < minHeader {
			return nil, fault.New(fault.CodeStreamTruncated, int64(sc.offset),
				"unit %d header is %d bytes, need %d", i, end-payload, minHeader)
		}
		u := Unit{Index: i, Offset: int64(sc.offset), Size: int64(end - sc.offset),
			HeaderSize: int64(sc.length)}
		var err error
		if kind == H264 {
			err = classifyH264(data[payload:end], int64(payload), &u)
		} else {
			err = classifyH265(data[payload:end], int64(payload), &u)
		}
		if err != nil {
			return nil, err
		}
		st.Units = append(st.Units, u)
	}
	return st, nil
}

func classifyH264(nal []byte, off int64, u *Unit) error {
	h := nal[0]
	if h&0x80 != 0 {
		return fault.New(fault.CodeStreamBadHeader, off, "H.264 forbidden_zero_bit set")
	}
	t := h & 0x1f
	if t == 0 || t > 23 {
		return fault.New(fault.CodeStreamBadUnit, off, "H.264 nal_unit_type %d", t)
	}
	u.Code = t
	switch {
	case t == 7 || t == 8:
		u.Type, u.ParamSet = UnitParamSet, true
	case t == 5:
		u.Type, u.Keyframe = UnitKeyframe, true
	case t >= 1 && t <= 4:
		u.Type = UnitDelta
	default:
		u.Type = UnitOther
	}
	return nil
}

func classifyH265(nal []byte, off int64, u *Unit) error {
	h0, h1 := nal[0], nal[1]
	if h0&0x80 != 0 {
		return fault.New(fault.CodeStreamBadHeader, off, "H.265 forbidden_zero_bit set")
	}
	t := (h0 >> 1) & 0x3f
	if t > 40 {
		return fault.New(fault.CodeStreamBadUnit, off, "H.265 nal_unit_type %d", t)
	}
	if h1&0x07 == 0 {
		return fault.New(fault.CodeStreamBadHeader, off, "H.265 temporal_id_plus1 is zero")
	}
	u.Code = t
	switch {
	case t == 32 || t == 33 || t == 34:
		u.Type, u.ParamSet = UnitParamSet, true
	case t >= 16 && t <= 21:
		u.Type, u.Keyframe = UnitKeyframe, true
	case t <= 31:
		u.Type = UnitDelta
	default:
		u.Type = UnitOther
	}
	return nil
}

// prefixLength is the sample-entry NAL length prefix size for MP4 samples.
func prefixLength(nalLengthSize int) int {
	if nalLengthSize < 1 || nalLengthSize > 4 {
		return 4
	}
	return nalLengthSize
}

// ParseLengthPrefixed splits an MP4 sample into NAL units using the
// lengthSizeMinusOne declared by avcC/hvcC.
func ParseLengthPrefixed(data []byte, kind Kind, nalLengthSize int) ([]Unit, error) {
	if kind != H264 && kind != H265 {
		return nil, fault.New(fault.CodeCodecUnsupported, fault.OffsetUnknown, "%v is not NAL-based", kind)
	}
	n := prefixLength(nalLengthSize)
	var units []Unit
	for pos := 0; pos < len(data); {
		if len(data)-pos < n {
			return nil, fault.New(fault.CodeStreamTruncated, int64(pos), "length prefix truncated")
		}
		var size int
		for i := 0; i < n; i++ {
			size = size<<8 | int(data[pos+i])
		}
		start := pos
		pos += n
		if size == 0 {
			return nil, fault.New(fault.CodeStreamBadUnit, int64(start), "zero-length NAL")
		}
		if pos+size > len(data) {
			return nil, fault.New(fault.CodeStreamTruncated, int64(start),
				"NAL declares %d bytes, %d remain", size, len(data)-pos)
		}
		minHeader := 1
		if kind == H265 {
			minHeader = 2
		}
		if size < minHeader {
			return nil, fault.New(fault.CodeStreamTruncated, int64(start), "NAL too short")
		}
		u := Unit{Index: len(units), Offset: int64(start), Size: int64(pos + size - start),
			HeaderSize: int64(n)}
		if kind == H264 {
			if err := classifyH264(data[pos:pos+size], int64(pos), &u); err != nil {
				return nil, err
			}
		} else if err := classifyH265(data[pos:pos+size], int64(pos), &u); err != nil {
			return nil, err
		}
		u.Offset = int64(start)
		units = append(units, u)
		pos += size
	}
	return units, nil
}
