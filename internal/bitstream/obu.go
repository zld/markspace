package bitstream

import (
	"fmt"

	"mediasync/internal/fault"
)

// AV1 OBU types.
const (
	OBUSequenceHeader  = 1
	OBUTemporalDelim   = 2
	OBUFrameHeader     = 3
	OBUTileGroup       = 4
	OBUMetadata        = 5
	OBUFrame           = 6
	OBURedundantHeader = 7
	OBUTileList        = 8
	OBUPadding         = 15
)

func obuTypeName(t int) string {
	switch t {
	case OBUSequenceHeader:
		return "sequence-header"
	case OBUTemporalDelim:
		return "temporal-delimiter"
	case OBUFrameHeader:
		return "frame-header"
	case OBUTileGroup:
		return "tile-group"
	case OBUMetadata:
		return "metadata"
	case OBUFrame:
		return "frame"
	case OBURedundantHeader:
		return "redundant-frame-header"
	case OBUTileList:
		return "tile-list"
	case OBUPadding:
		return "padding"
	default:
		return fmt.Sprintf("obu-%d", t)
	}
}

// leb128 reads an unsigned LEB128 value with a hard cap on both the number of
// bytes and the decoded value.
func leb128(data []byte, p int) (uint64, int, bool, bool) {
	var v uint64
	for i := 0; i < 8; i++ {
		if p+i >= len(data) {
			return 0, 0, false, false // truncated
		}
		b := data[p+i]
		v |= uint64(b&0x7f) << (7 * uint(i))
		if b&0x80 == 0 {
			return v, i + 1, true, false
		}
	}
	return 0, 0, false, true // over-long encoding
}

// seqHeader is the handful of sequence-header fields needed to locate
// frame_type in a frame header.
type seqHeader struct {
	reducedStill bool
	still        bool
	valid        bool
}

// ScanAV1 walks a low-overhead AV1 OBU stream. Each OBU must carry its own
// size field; an OBU without one can only extend to the end of the data and is
// therefore reported instead of guessed.
func ScanAV1(data []byte, expected int64) ScanResult {
	res := ScanResult{Codec: CodecAV1, Expected: expected, DamagedFrom: -1, Faults: fault.Report{Stage: "bitstream"}}
	n := int64(len(data))
	if expected >= 0 && n < expected {
		res.DamagedFrom = n
		res.Faults.Add(fault.Fault{Kind: fault.KindTruncatedSegment,
			Bytes:  &fault.ByteRange{Start: n, End: expected},
			Detail: fmt.Sprintf("stream ends %d bytes before the declared length", expected-n)})
	}
	if n > MaxScanBytes {
		res.Faults.Add(fault.Fault{Kind: fault.KindIllegalLength,
			Bytes:  &fault.ByteRange{Start: MaxScanBytes, End: n},
			Detail: fmt.Sprintf("scan capped at %d of %d bytes", MaxScanBytes, n)})
		data = data[:MaxScanBytes]
	}
	res.Scanned = int64(len(data))

	var seq seqHeader
	p := 0
	for p < len(data) {
		start := p
		hdr := data[p]
		if hdr&0x80 != 0 {
			res.Faults.Add(fault.Fault{Kind: fault.KindForbiddenBit,
				Bytes:  &fault.ByteRange{Start: int64(start), End: int64(start + 1)},
				Detail: "AV1 obu_forbidden_bit set"})
			// Only a temporal delimiter byte can realign the scan; otherwise
			// stop rather than invent a boundary.
			if next := findOBUDelimiter(data, p+1); next >= 0 {
				p = next
				continue
			}
			break
		}
		obuType := int(hdr>>3) & 0x0f
		extFlag := hdr&0x04 != 0
		hasSize := hdr&0x02 != 0
		headerLen := 1
		if extFlag {
			headerLen++
		}
		if start+headerLen > len(data) {
			res.Faults.Add(fault.Fault{Kind: fault.KindIncompleteHeader,
				Bytes:  &fault.ByteRange{Start: int64(start), End: int64(len(data))},
				Detail: "OBU header truncated"})
			break
		}
		if !hasSize {
			res.Faults.Add(fault.Fault{Kind: fault.KindIllegalLength,
				Bytes:  &fault.ByteRange{Start: int64(start), End: int64(len(data))},
				Detail: "OBU has no size field; extent cannot be confirmed"})
			break
		}
		size, sizeLen, ok, overlong := leb128(data, start+headerLen)
		if overlong {
			res.Faults.Add(fault.Fault{Kind: fault.KindIllegalLength,
				Bytes:  &fault.ByteRange{Start: int64(start + headerLen), End: int64(minInt(start+headerLen+8, len(data)))},
				Detail: "OBU size LEB128 is over-long"})
			break
		}
		if !ok {
			res.Faults.Add(fault.Fault{Kind: fault.KindIncompleteHeader,
				Bytes:  &fault.ByteRange{Start: int64(start + headerLen), End: int64(len(data))},
				Detail: "OBU size LEB128 truncated"})
			break
		}
		payloadStart := start + headerLen + sizeLen
		if size > MaxUnitLen {
			res.Faults.Add(fault.Fault{Kind: fault.KindIllegalLength,
				Bytes:  &fault.ByteRange{Start: int64(payloadStart), End: int64(len(data))},
				Detail: fmt.Sprintf("OBU payload length %d exceeds limit %d", size, MaxUnitLen)})
			break
		}
		end := int64(payloadStart) + int64(size)
		unit := Unit{Index: len(res.Units), Start: int64(start), End: end,
			Type: obuType, TypeName: obuTypeName(obuType), HeaderLen: headerLen + sizeLen,
			PayloadStart: int64(payloadStart), Complete: true, SliceHeaderComplete: true}
		if end > int64(len(data)) {
			unit.End = int64(len(data))
			unit.Complete = false
			res.Faults.Add(fault.Fault{Kind: fault.KindTruncatedSegment,
				Bytes:  &fault.ByteRange{Start: int64(payloadStart), End: end},
				Detail: fmt.Sprintf("OBU payload declares %d bytes, %d present", size, int64(len(data))-int64(payloadStart))})
			res.Units = append(res.Units, unit)
			break
		}
		payload := data[payloadStart:end]

		switch obuType {
		case OBUSequenceHeader:
			seq = parseAV1SeqHeader(payload)
			if !seq.valid {
				unit.Complete = false
				res.Faults.Add(fault.Fault{Kind: fault.KindIncompleteHeader,
					Bytes:  &fault.ByteRange{Start: int64(payloadStart), End: end},
					Detail: "sequence header truncated"})
			}
		case OBUFrameHeader, OBUFrame:
			if !seq.valid {
				// Without a sequence header the frame type cannot be trusted.
				res.Faults.Add(fault.Fault{Kind: fault.KindMissingAnchor,
					Bytes:  &fault.ByteRange{Start: int64(start), End: end},
					Detail: "frame OBU before a valid sequence header"})
				break
			}
			keyframe, first, complete := parseAV1FrameHeader(payload, seq)
			unit.Keyframe = keyframe
			unit.FirstSlice = first
			unit.SliceHeaderComplete = complete
			if !complete {
				unit.Complete = false
				res.Faults.Add(fault.Fault{Kind: fault.KindIncompleteHeader,
					Bytes:  &fault.ByteRange{Start: int64(payloadStart), End: end},
					Detail: "frame header truncated"})
			}
			if first {
				res.Frames++
				if keyframe {
					res.Keyframes++
				}
			}
		}
		res.Units = append(res.Units, unit)
		if len(res.Units) >= MaxUnits {
			res.Faults.Add(fault.Fault{Kind: fault.KindIllegalLength,
				Bytes:  &fault.ByteRange{Start: int64(start), End: n},
				Detail: fmt.Sprintf("unit count exceeds %d", MaxUnits)})
			break
		}
		p = int(end)
	}
	return res
}

// findOBUDelimiter finds the next temporal-delimiter OBU header byte, which is
// the only syntax that can be re-anchored after corrupt data.
func findOBUDelimiter(data []byte, from int) int {
	for p := from; p < len(data); p++ {
		h := data[p]
		if h&0x80 == 0 && int(h>>3)&0x0f == OBUTemporalDelim && h&0x01 == 0 {
			return p
		}
	}
	return -1
}

func parseAV1SeqHeader(payload []byte) seqHeader {
	br := newBitReader(payload)
	if _, ok := br.bits(3); !ok { // seq_profile
		return seqHeader{}
	}
	still, ok := br.bits(1)
	if !ok {
		return seqHeader{}
	}
	reduced, ok := br.bits(1)
	if !ok {
		return seqHeader{}
	}
	return seqHeader{still: still == 1, reducedStill: reduced == 1, valid: true}
}

// parseAV1FrameHeader extracts frame_type and show_frame. It returns
// first=true for a shown key frame, which is how AV1 signals a random access
// point in a low-overhead stream.
func parseAV1FrameHeader(payload []byte, seq seqHeader) (keyframe, first, complete bool) {
	br := newBitReader(payload)
	if seq.reducedStill {
		ft, ok := br.bits(2)
		if !ok {
			return false, false, false
		}
		// reduced_still_picture_header implies show_frame=1.
		return ft == 0, true, true
	}
	showExisting, ok := br.bits(1)
	if !ok {
		return false, false, false
	}
	if showExisting == 1 {
		// show_existing_frame displays an already coded frame; it is not a
		// coded picture start and never a keyframe.
		return false, false, true
	}
	ft, ok := br.bits(2)
	if !ok {
		return false, false, false
	}
	show, ok := br.bits(1)
	if !ok {
		return false, false, false
	}
	if show != 1 {
		return false, false, true
	}
	return ft == 0, true, true
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
