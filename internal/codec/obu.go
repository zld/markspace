package codec

import (
	"fmt"

	"media-check/internal/fault"
)

// AV1 OBU types used by this kernel.
const (
	obuSequenceHeader = 1
	obuTemporalDelim  = 2
	obuFrameHeader    = 3
	obuTileGroup      = 4
	obuMetadata       = 5
	obuFrame          = 6
	obuRedundantHdr   = 7
	obuPadding        = 15
)

// bitReader reads MSB-first bits from a byte slice.
type bitReader struct {
	data []byte
	pos  int // bit position
}

func (b *bitReader) remaining() int { return len(b.data)*8 - b.pos }

func (b *bitReader) bit() (uint8, error) {
	if b.pos >= len(b.data)*8 {
		return 0, fmt.Errorf("bit reader exhausted")
	}
	v := (b.data[b.pos>>3] >> (7 - uint(b.pos&7))) & 1
	b.pos++
	return v, nil
}

func (b *bitReader) bits(n int) (uint32, error) {
	if n < 0 || n > 32 {
		return 0, fmt.Errorf("bad bit count %d", n)
	}
	var v uint32
	for i := 0; i < n; i++ {
		bit, err := b.bit()
		if err != nil {
			return 0, err
		}
		v = v<<1 | uint32(bit)
	}
	return v, nil
}

// seqState holds the sequence-level fields needed to parse frame headers.
type seqState struct {
	present        bool
	reducedStill   bool
	streamOffset   int64
	seqHeaderBytes []byte
}

// readSeqHeader parses the leading fields of a sequence header OBU payload.
func readSeqHeader(payload []byte) (reducedStill bool, err error) {
	br := &bitReader{data: payload}
	if _, err := br.bits(3); err != nil { // seq_profile
		return false, err
	}
	if _, err := br.bits(1); err != nil { // still_picture
		return false, err
	}
	reduced, err := br.bits(1)
	if err != nil {
		return false, err
	}
	return reduced == 1, nil
}

// frameIsKey reads just enough of a frame header to classify a shown frame.
// It stops after show_frame so it never depends on the deeper header syntax.
func frameIsKey(payload []byte, reducedStill bool) (key bool, shown bool, err error) {
	br := &bitReader{data: payload}
	if reducedStill {
		// reduced_still_picture_header implies KEY_FRAME with show_frame=1.
		return true, true, nil
	}
	showExisting, err := br.bit()
	if err != nil {
		return false, false, err
	}
	if showExisting == 1 {
		return false, true, nil
	}
	frameType, err := br.bits(2)
	if err != nil {
		return false, false, err
	}
	show, err := br.bit()
	if err != nil {
		return false, false, err
	}
	return frameType == 0 && show == 1, show == 1, nil
}

// leb128 reads a variable-length OBU size.
func leb128(data []byte, off int) (val uint64, used int, err error) {
	for i := 0; i < 8; i++ {
		if off+i >= len(data) {
			return 0, 0, fmt.Errorf("truncated leb128")
		}
		b := data[off+i]
		val |= uint64(b&0x7f) << (7 * uint(i))
		if b&0x80 == 0 {
			return val, i + 1, nil
		}
	}
	return 0, 0, fmt.Errorf("leb128 too long")
}

func parseOBU(data []byte, kind Kind, limit Limit) (*Stream, error) {
	return parseOBUWith(data, kind, limit, true)
}

// ParseSample parses an OBU fragment (a container sample) that may begin
// without a sequence header. The full-stream parser is preferred for complete
// streams; this variant exists so per-sample boundaries can be compared with
// the stream without requiring every sample to be self-contained.
func ParseSample(data []byte, kind Kind, nalLength int) (*Stream, error) {
	if kind != AV1 {
		units, err := ParseLengthPrefixed(data, kind, nalLength)
		if err != nil {
			return nil, err
		}
		return &Stream{Codec: kind, Size: int64(len(data)), Units: units}, nil
	}
	return parseOBUWith(data, kind, Limit{}, false)
}

func parseOBUWith(data []byte, kind Kind, limit Limit, requireSeq bool) (*Stream, error) {
	if limit == (Limit{}) {
		limit = DefaultLimits
	}
	st := &Stream{Codec: kind, Size: int64(len(data))}
	var seq seqState
	for pos := 0; pos < len(data); {
		start := pos
		h := data[pos]
		if h&0x80 != 0 {
			return nil, fault.New(fault.CodeStreamBadHeader, int64(pos), "AV1 forbidden bit set")
		}
		obuType := (h >> 3) & 0x0f
		ext := h&0x04 != 0
		hasSize := h&0x02 != 0
		if h&0x01 != 0 {
			return nil, fault.New(fault.CodeStreamBadHeader, int64(pos), "AV1 reserved bit set")
		}
		pos++
		if ext {
			if pos >= len(data) {
				return nil, fault.New(fault.CodeStreamTruncated, int64(start), "OBU extension missing")
			}
			pos++
		}
		if !hasSize {
			return nil, fault.New(fault.CodeStreamBadHeader, int64(start),
				"OBU type %d has no size field", obuType)
		}
		size, used, err := leb128(data, pos)
		if err != nil {
			return nil, fault.New(fault.CodeStreamTruncated, int64(start), "%v", err)
		}
		pos += used
		if size > uint64(len(data)-pos) {
			return nil, fault.New(fault.CodeStreamTruncated, int64(start),
				"OBU type %d declares %d payload bytes, %d remain", obuType, size, len(data)-pos)
		}
		payload := data[pos : pos+int(size)]
		unit := Unit{Index: len(st.Units), Offset: int64(start),
			Size: int64(pos + int(size) - start), HeaderSize: int64(pos - start), Code: obuType}
		switch obuType {
		case obuSequenceHeader:
			reduced, err := readSeqHeader(payload)
			if err != nil {
				return nil, fault.New(fault.CodeStreamBadHeader, int64(pos), "sequence header: %v", err)
			}
			seq = seqState{present: true, reducedStill: reduced, streamOffset: int64(start),
				seqHeaderBytes: data[start : pos+int(size)]}
			st.SeqHeader = data[start : pos+int(size)]
			unit.Type, unit.ParamSet = UnitParamSet, true
		case obuFrame, obuFrameHeader:
			// Mid-governed fragments (for example a temporal unit extracted
			// without its sequence header) cannot be classified. They are
			// valid OBU boundaries, so they are kept as "other" rather than
			// rejected; the full stream still requires a sequence header.
			if !seq.present {
				unit.Type = UnitOther
				break
			}
			key, shown, err := frameIsKey(payload, seq.reducedStill)
			if err != nil {
				return nil, fault.New(fault.CodeStreamBadHeader, int64(pos), "frame header: %v", err)
			}
			switch {
			case key:
				unit.Type, unit.Keyframe = UnitKeyframe, true
			case shown:
				unit.Type = UnitDelta
			default:
				unit.Type = UnitOther
			}
		case obuTemporalDelim, obuTileGroup, obuMetadata, obuRedundantHdr, obuPadding:
			unit.Type = UnitOther
		default:
			unit.Type = UnitOther
		}
		st.Units = append(st.Units, unit)
		if len(st.Units) > limit.MaxUnits {
			return nil, fault.New(fault.CodeStreamOversize, int64(start),
				"more than %d units", limit.MaxUnits)
		}
		pos += int(size)
	}
	if len(st.Units) == 0 {
		return nil, fault.New(fault.CodeStreamEmpty, 0, "no OBU found")
	}
	if requireSeq && !seq.present {
		return nil, fault.New(fault.CodeStreamBadHeader, 0, "stream has no sequence header")
	}
	return st, nil
}
