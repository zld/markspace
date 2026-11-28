package bitstream

import (
	"fmt"

	"mediasync/internal/fault"
)

// ScanResult is the outcome of scanning one raw bitstream.
type ScanResult struct {
	Codec     Codec  `json:"codec"`
	Units     []Unit `json:"units"`
	Frames    int    `json:"frames"`
	Keyframes int    `json:"keyframes"`
	Scanned   int64  `json:"scanned"`
	Expected  int64  `json:"expected"`
	// DamagedFrom is the offset where confirmed data ends; units extending
	// past it are sourced from a truncated region. -1 means the stream is
	// complete.
	DamagedFrom int64        `json:"damaged_from"`
	Faults      fault.Report `json:"faults"`
}

// InDamagedRegion reports whether the half-open extent [start,end) touches or
// extends past the last confirmed byte of the stream.
func (r ScanResult) InDamagedRegion(start, end int64) bool {
	return r.DamagedFrom >= 0 && end > r.DamagedFrom
}

// Scan dispatches to the scanner for codec. expected is the size declared by
// the manifest; a shorter buffer is reported as a truncated tail so that a
// cut stream is never mistaken for a complete one. A negative expected size
// disables the check.
func Scan(codec Codec, data []byte, expected int64) (ScanResult, error) {
	switch codec {
	case CodecH264:
		return scanAnnexB(codec, data, expected), nil
	case CodecH265:
		return scanAnnexB(codec, data, expected), nil
	case CodecAV1:
		return ScanAV1(data, expected), nil
	default:
		return ScanResult{}, fmt.Errorf("bitstream: unsupported codec %q", codec)
	}
}

// nalInfo decodes the NAL header for a codec.
type nalInfo struct {
	headerLen int
	typeCode  int
	refIDC    int
	forbidden bool
	// detail explains a fatal header problem.
	detail string
}

func parseH264NAL(u []byte) nalInfo {
	if len(u) < 1 {
		return nalInfo{detail: "empty NAL unit"}
	}
	b := u[0]
	info := nalInfo{headerLen: 1, forbidden: b&0x80 != 0, refIDC: int(b>>5) & 3, typeCode: int(b & 0x1f)}
	if info.forbidden {
		info.detail = "H.264 forbidden_zero_bit set"
	}
	if info.typeCode == 0 {
		info.detail = "H.264 NAL type 0 is unspecified"
	}
	return info
}

func parseH265NAL(u []byte) nalInfo {
	if len(u) < 2 {
		return nalInfo{detail: "incomplete H.265 NAL header"}
	}
	b0, b1 := u[0], u[1]
	info := nalInfo{headerLen: 2, forbidden: b0&0x80 != 0, typeCode: int(b0>>1) & 0x3f, refIDC: int(b1 & 7)}
	if info.forbidden {
		info.detail = "H.265 forbidden_zero_bit set"
	}
	if b1&7 == 0 {
		info.detail = "H.265 nuh_temporal_id_plus1 is zero"
	}
	return info
}

func h264TypeName(t int) string {
	switch t {
	case 1:
		return "slice-non-idr"
	case 2:
		return "slice-partition-a"
	case 3:
		return "slice-partition-b"
	case 4:
		return "slice-partition-c"
	case 5:
		return "slice-idr"
	case 6:
		return "sei"
	case 7:
		return "sps"
	case 8:
		return "pps"
	case 9:
		return "aud"
	case 10:
		return "end-of-sequence"
	case 11:
		return "end-of-stream"
	case 12:
		return "filler"
	case 14:
		return "prefix-nal"
	case 15:
		return "subset-sps"
	default:
		return fmt.Sprintf("nal-%d", t)
	}
}

func h265TypeName(t int) string {
	switch {
	case t <= 9:
		return fmt.Sprintf("trail-%d", t)
	case t == 16:
		return "bla-w-lp"
	case t == 17:
		return "bla-w-radl"
	case t == 18:
		return "bla-n-lp"
	case t == 19:
		return "idr-w-radl"
	case t == 20:
		return "idr-n-lp"
	case t == 21:
		return "cra"
	case t >= 32 && t <= 34:
		return []string{"vps", "sps", "pps"}[t-32]
	case t == 35:
		return "aud"
	case t == 39 || t == 40:
		return "sei"
	default:
		return fmt.Sprintf("nal-%d", t)
	}
}

func isH264VCL(t int) bool { return t >= 1 && t <= 5 }

func isH265VCL(t int) bool { return t <= 31 }

// h264Keyframe reports whether a VCL NAL begins an IDR picture.
func h264Keyframe(t int) bool { return t == 5 }

// h265Keyframe reports whether a VCL NAL begins an IRAP picture. Random access
// (BLA/CRA/IDR) all start cleanly decodable output.
func h265Keyframe(t int) bool { return t >= 16 && t <= 21 }

// startCodeLen returns the length of a start code at data[p:], or 0.
func startCodeLen(data []byte, p int) int {
	if p+3 <= len(data) && data[p] == 0 && data[p+1] == 0 && data[p+2] == 1 {
		return 3
	}
	if p+4 <= len(data) && data[p] == 0 && data[p+1] == 0 && data[p+2] == 0 && data[p+3] == 1 {
		return 4
	}
	return 0
}

// nextStartCode returns the index and length of the next start code at or
// after from.
func nextStartCode(data []byte, from int) (int, int) {
	for p := from; p+3 <= len(data); p++ {
		if data[p] != 0 {
			continue
		}
		if n := startCodeLen(data, p); n != 0 {
			return p, n
		}
	}
	return -1, 0
}

func scanAnnexB(codec Codec, data []byte, expected int64) ScanResult {
	res := ScanResult{Codec: codec, Expected: expected, DamagedFrom: -1, Faults: fault.Report{Stage: "bitstream"}}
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

	pos, codeLen := nextStartCode(data, 0)
	if pos < 0 {
		if len(data) > 0 {
			res.Faults.Add(fault.Fault{Kind: fault.KindIncompleteHeader,
				Bytes:  &fault.ByteRange{Start: 0, End: n},
				Detail: "no Annex B start code found"})
		}
		return res
	}
	if pos > 0 {
		// Bytes before the first start code cannot be anchored to a unit.
		res.Faults.Add(fault.Fault{Kind: fault.KindTruncatedSegment,
			Bytes:  &fault.ByteRange{Start: 0, End: int64(pos)},
			Detail: "leading bytes precede the first start code"})
	}

	for pos >= 0 {
		payloadStart := pos + codeLen
		next, _ := nextStartCode(data, payloadStart)
		end := len(data)
		if next >= 0 {
			end = next
		}
		// Trailing zero bytes before the next start code belong to the next
		// code's leading_zero_8bits; trim them from this unit so ranges are
		// tight and deterministic.
		for end > payloadStart && data[end-1] == 0 {
			end--
		}
		unit := Unit{Start: int64(pos), End: int64(end), PayloadStart: int64(payloadStart),
			TypeName: "", Complete: true, SliceHeaderComplete: true}
		unit.Index = len(res.Units)
		header := data[payloadStart:end]
		info := parseH264NAL(header)
		if codec == CodecH265 {
			info = parseH265NAL(header)
		}
		unit.Type = info.typeCode
		if codec == CodecH265 {
			unit.TypeName = h265TypeName(info.typeCode)
		} else {
			unit.TypeName = h264TypeName(info.typeCode)
		}
		unit.HeaderLen = info.headerLen
		unit.PayloadStart = int64(payloadStart + info.headerLen)

		if info.detail != "" {
			sev := fault.Severity(0)
			kind := fault.KindIncompleteHeader
			switch {
			case info.forbidden:
				kind = fault.KindForbiddenBit
			case len(header) < info.headerLen:
				kind = fault.KindIncompleteHeader
			case codec == CodecH264 && info.typeCode == 0:
				kind = fault.KindUnsupportedCodec
				sev = fault.SevWarning
			default:
				kind = fault.KindIncompleteHeader
			}
			unit.Complete = false
			unit.SliceHeaderComplete = false
			rng := fault.ByteRange{Start: int64(pos), End: int64(end)}
			if kind == fault.KindIncompleteHeader {
				rng = fault.ByteRange{Start: int64(pos), End: minInt64(int64(end), int64(pos)+int64(codeLen)+int64(info.headerLen))}
			}
			res.Faults.Add(fault.Fault{Kind: kind, Severity: sev, Bytes: &rng, Detail: info.detail})
			// Only a confirmed next start code allows scanning to continue.
			if next < 0 {
				res.Units = append(res.Units, unit)
				break
			}
			pos = next
			codeLen = startCodeLen(data, next)
			continue
		}

		vcl := isH264VCL(info.typeCode)
		keyframe := h264Keyframe(info.typeCode)
		if codec == CodecH265 {
			vcl = isH265VCL(info.typeCode)
			keyframe = h265Keyframe(info.typeCode)
		}
		if next < 0 && res.DamagedFrom >= 0 {
			// The stream declares more bytes than are present. The last unit
			// runs to the buffer end without a following start code, so its
			// extent cannot be confirmed.
			unit.Complete = false
			rng := fault.ByteRange{Start: int64(pos), End: int64(end)}
			res.Faults.Add(fault.Fault{Kind: fault.KindTruncatedSegment, Bytes: &rng,
				Detail: "trailing unit extent cannot be confirmed before the damaged tail"})
		}
		if vcl {
			firstSlice, complete := parseFirstSlice(codec, header[info.headerLen:])
			unit.FirstSlice = firstSlice
			unit.SliceHeaderComplete = complete
			unit.Keyframe = keyframe && firstSlice
			if !complete {
				unit.Complete = false
				rng := fault.ByteRange{Start: int64(pos), End: int64(end)}
				res.Faults.Add(fault.Fault{Kind: fault.KindIncompleteHeader, Bytes: &rng,
					Detail: "slice header truncated"})
			}
			if firstSlice {
				res.Frames++
				if unit.Keyframe {
					res.Keyframes++
				}
			}
		}
		res.Units = append(res.Units, unit)
		if len(res.Units) >= MaxUnits {
			res.Faults.Add(fault.Fault{Kind: fault.KindIllegalLength,
				Bytes:  &fault.ByteRange{Start: int64(pos), End: n},
				Detail: fmt.Sprintf("unit count exceeds %d", MaxUnits)})
			return res
		}
		if next < 0 {
			break
		}
		pos = next
		codeLen = startCodeLen(data, next)
	}
	return res
}

// parseFirstSlice reads just enough slice-header syntax to tell whether the
// NAL begins a picture. It returns false and complete=false when the header
// is cut off.
func parseFirstSlice(codec Codec, rbsp []byte) (first bool, complete bool) {
	br := newBitReader(rbsp)
	if codec == CodecH265 {
		v, ok := br.bits(1)
		if !ok {
			return false, false
		}
		return v == 1, true
	}
	firstMB, ok := br.ue()
	if !ok {
		return false, false
	}
	if _, ok := br.ue(); !ok { // slice_type
		return false, false
	}
	if _, ok := br.ue(); !ok { // pic_parameter_set_id
		return false, false
	}
	return firstMB == 0, true
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// bitReader is a bounded MSB-first RBSP reader.
type bitReader struct {
	data []byte
	pos  int
}

func newBitReader(b []byte) *bitReader { return &bitReader{data: b} }

func (r *bitReader) bits(n int) (int, bool) {
	v := 0
	for i := 0; i < n; i++ {
		byteIdx := r.pos / 8
		if byteIdx >= len(r.data) {
			return 0, false
		}
		bit := (r.data[byteIdx] >> (7 - uint(r.pos%8))) & 1
		v = v<<1 | int(bit)
		r.pos++
	}
	return v, true
}

// ue reads an unsigned Exp-Golomb code, rejecting pathological runs.
func (r *bitReader) ue() (int, bool) {
	zeros := 0
	for {
		b, ok := r.bits(1)
		if !ok {
			return 0, false
		}
		if b == 1 {
			break
		}
		zeros++
		if zeros > 31 {
			return 0, false
		}
	}
	var rest int
	for i := 0; i < zeros; i++ {
		b, ok := r.bits(1)
		if !ok {
			return 0, false
		}
		rest = rest<<1 | b
	}
	return (1 << uint(zeros)) - 1 + rest, true
}
