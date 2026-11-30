package scan

import "medialint/internal/model"

// NAL unit types.
const (
	// H.264
	h264NonIDR = 1
	h264PartA  = 2
	h264IDR    = 5
	h264SEI    = 6
	h264SPS    = 7
	h264PPS    = 8
	h264AUD    = 9
	h264EOS    = 10
	h264EOB    = 11

	// H.265
	h265BLAWLP   = 16
	h265BLAWRADL = 17
	h265BLANLP   = 18
	h265IDRWRADL = 19
	h265IDRNLP   = 20
	h265CRA      = 21
	h265VPS      = 32
	h265SPS      = 33
	h265PPS      = 34
	h265AUD      = 35
	h265EOS      = 36
	h265EOB      = 37
	h265SEI      = 39
)

// startCode is one located Annex-B start code.
type startCode struct {
	off  int64 // offset of the first byte of the start code
	code int   // 3 or 4
}

func (s startCode) payload() int64 { return s.off + int64(s.code) }

// findStartCodes returns every Annex-B start code in data, in order.
func findStartCodes(data []byte) []startCode {
	var out []startCode
	for i := 0; i+2 < len(data); i++ {
		if data[i] != 0 || data[i+1] != 0 {
			continue
		}
		if data[i+2] == 1 {
			out = append(out, startCode{off: int64(i), code: 3})
			i += 2
			continue
		}
		// 00 00 00 01: the extra zero is itself the leading byte.
		if data[i+2] == 0 && i+3 < len(data) && data[i+3] == 1 {
			out = append(out, startCode{off: int64(i), code: 4})
			i += 3
		}
	}
	return out
}

// scanNAL scans an H.264 or H.265 Annex-B stream.
//
// Start codes are preserved as offset markers: a unit begins at its start
// code and ends at the next start code. A trailing unit that has no following
// start code is only complete when it carries an explicit end-of-stream or
// end-of-sequence NAL; otherwise its boundary cannot be proven and it is
// reported truncated, never indexed. Corrupt units do not stop the scan
// because the next start code still gives a confirmable boundary.
func scanNAL(data []byte, codec Codec) Result {
	res := Result{Codec: codec, Size: int64(len(data)), FirstOffset: -1}
	codes := findStartCodes(data)
	if len(codes) == 0 {
		res.add(model.NewError(model.CodeScanNoUnit, "scan", "video").
			WithBytes(model.ByteRange{Start: 0, End: int64(len(data))}).
			WithFailByte(0).
			WithDetail("no Annex-B start code in %d bytes", len(data)))
		res.finish()
		return res
	}
	if codes[0].off > 0 {
		res.add(model.NewError(model.CodeScanTrailingBytes, "scan", "video").
			WithBytes(model.ByteRange{Start: 0, End: codes[0].off}).
			WithFailByte(0).
			WithDetail("%d bytes before the first start code are not part of any unit", codes[0].off))
	}
	res.FirstOffset = codes[0].off

	for i, sc := range codes {
		end := int64(len(data))
		complete := false
		var next int64 = -1
		if i+1 < len(codes) {
			next = codes[i+1].off
			end = next
			complete = true
		}
		payload := sc.payload()

		// A start code with nothing after it inside the buffer cannot be a
		// unit at all; report it and move on.
		if payload >= end {
			res.add(model.NewError(model.CodeScanCorrupt, "scan", "malformed").
				WithBytes(model.ByteRange{Start: sc.off, End: end}).
				WithFailByte(payload).
				WithDetail("start code at %d has no NAL header", sc.off))
			res.addUnit(Unit{
				Codec: codec, Kind: KindFrame, Name: "malformed",
				Start: sc.off, HeaderLen: sc.code, PayloadStart: payload, End: end,
				Complete: false, Truncated: true, Corrupt: true,
			})
			continue
		}

		var kind UnitKind
		var name string
		var key, corrupt bool
		var detail string
		switch codec {
		case CodecH264:
			kind, name, key, corrupt, detail = classifyH264(data[payload])
		case CodecH265:
			if payload+1 >= end {
				corrupt = true
				kind, name, detail = KindFrame, "malformed", "H.265 NAL header is two bytes"
				break
			}
			kind, name, key, corrupt, detail = classifyH265(data[payload], data[payload+1])
		}

		// A trailing unit without a following start code: trust it only if
		// it carries an explicit stream terminator.
		if kind == KindEndOfStream {
			complete = true
		}
		truncated := !complete
		if truncated {
			res.add(model.NewError(model.CodeScanTruncated, "scan", name).
				WithBytes(model.ByteRange{Start: sc.off, End: end}).
				WithFailByte(end).
				WithDeviations(0, 0).
				WithDetail("unit at %d has no following start code; end boundary unconfirmed", sc.off))
		}
		if corrupt {
			res.add(model.NewError(model.CodeScanCorrupt, "scan", name).
				WithBytes(model.ByteRange{Start: sc.off, End: end}).
				WithFailByte(payload).
				WithDetail("%s", detail))
		}
		if kind == KindFrame && !corrupt && complete {
			// Extra structural checks that make a frame unusable.
			if err := validateNALPayload(codec, data[payload:end]); err != nil {
				corrupt = true
				res.add(err.
					WithBytes(model.ByteRange{Start: sc.off, End: end}).
					WithFailByte(payload))
			}
		}

		res.addUnit(Unit{
			Codec:        codec,
			Kind:         kind,
			Name:         name,
			Start:        sc.off,
			HeaderLen:    sc.code,
			PayloadStart: payload,
			End:          end,
			Keyframe:     key,
			Complete:     complete,
			Truncated:    truncated,
			Corrupt:      corrupt,
			Detail:       detail,
		})
	}
	res.finish()
	return res
}

func classifyH264(h byte) (UnitKind, string, bool, bool, string) {
	if h&0x80 != 0 {
		// forbidden_zero_bit set: the NAL header cannot be trusted.
		return KindFrame, "forbidden-bit", false, true, "H.264 forbidden_zero_bit is set"
	}
	nalType := h & 0x1f
	switch nalType {
	case h264SPS:
		return KindParameterSet, "sps", false, false, ""
	case h264PPS:
		return KindParameterSet, "pps", false, false, ""
	case h264SEI:
		return KindSEI, "sei", false, false, ""
	case h264AUD:
		return KindMetadata, "aud", false, false, ""
	case h264EOS, h264EOB:
		return KindEndOfStream, "eos", false, false, ""
	case h264IDR:
		return KindFrame, "idr", true, false, ""
	case h264NonIDR, h264PartA:
		// Only an IDR slice is a random-access point; the NRI bits say
		// whether the picture is a reference, not whether it is a keyframe.
		return KindFrame, "slice", false, false, ""
	default:
		// Reserved / unspecified NAL types are treated as frames so that the
		// caller can still bound them; the index validator will object.
		return KindFrame, "slice", false, false, ""
	}
}

func classifyH265(b0, b1 byte) (UnitKind, string, bool, bool, string) {
	if b0&0x80 != 0 {
		return KindFrame, "forbidden-bit", false, true, "H.265 forbidden_zero_bit is set"
	}
	nalType := (b0 >> 1) & 0x3f
	switch nalType {
	case h265VPS:
		return KindParameterSet, "vps", false, false, ""
	case h265SPS:
		return KindParameterSet, "sps", false, false, ""
	case h265PPS:
		return KindParameterSet, "pps", false, false, ""
	case h265SEI:
		return KindSEI, "sei", false, false, ""
	case h265AUD:
		return KindMetadata, "aud", false, false, ""
	case h265EOS, h265EOB:
		return KindEndOfStream, "eos", false, false, ""
	case h265IDRWRADL, h265IDRNLP, h265BLAWLP, h265BLAWRADL, h265BLANLP, h265CRA:
		return KindFrame, "irnap", true, false, ""
	default:
		// Trailing picture NAL types 0..15 are non-key frames.
		if nalType <= 15 {
			return KindFrame, "trail", false, false, ""
		}
		return KindFrame, "reserved", false, false, ""
	}
}

// validateNALPayload performs structural checks that can be done without
// decoding. It returns a structured error (without byte/time attachments),
// or nil.
func validateNALPayload(codec Codec, nal []byte) *model.Error {
	if codec == CodecH264 {
		if len(nal) < 2 {
			return model.NewError(model.CodeScanCorrupt, "scan", "slice").
				WithDetail("H.264 slice NAL is %d bytes, need at least 2", len(nal))
		}
		return nil
	}
	if len(nal) < 3 {
		return model.NewError(model.CodeScanCorrupt, "scan", "slice").
			WithDetail("H.265 slice NAL is %d bytes, need at least 3", len(nal))
	}
	return nil
}
