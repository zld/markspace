package scan

import (
	"medialint/internal/model"
)

// AV1 OBU types.
const (
	obuSequenceHeader    = 1
	obuTemporalDelimiter = 2
	obuFrameHeader       = 3
	obuTileGroup         = 4
	obuMetadata          = 5
	obuFrame             = 6
	obuRedundantFrameHdr = 7
	obuTileList          = 8
	obuPadding           = 15
)

// scanOBU scans a low-overhead OBU stream (Annex-B style size fields, without
// the temporal-unit framing of ivf). Each OBU header plus its encoded size is
// preserved as an offset so the caller can map the unit back to file bytes.
func scanOBU(data []byte) Result {
	res := Result{Codec: CodecAV1, Size: int64(len(data)), FirstOffset: -1}
	var off int64
	seenAny := false
	for off < int64(len(data)) {
		hdrStart := off
		if !looksLikeOBUHeader(data, off) {
			// Resynchronise: skip to the next byte that parses as an OBU.
			next := resyncOBU(data, off+1)
			if next < 0 {
				res.add(model.NewError(model.CodeScanCorrupt, "scan", "obu").
					WithBytes(model.ByteRange{Start: off, End: int64(len(data))}).
					WithFailByte(off).
					WithDetail("no valid OBU header found while resynchronising"))
				off = int64(len(data))
				break
			}
			res.add(model.NewError(model.CodeScanResyncRecover, "scan", "obu").
				WithBytes(model.ByteRange{Start: off, End: next}).
				WithFailByte(off).
				WithDetail("skipped %d bytes of non-OBU data", next-off))
			off = next
			continue
		}
		seenAny = true
		if res.FirstOffset < 0 {
			res.FirstOffset = hdrStart
		}
		b0 := data[off]
		hasExtension := b0&0x04 != 0
		hasSize := b0&0x02 != 0
		obuType := (b0 >> 3) & 0x0f
		headerLen := int64(1)
		if hasExtension {
			headerLen++
		}
		if !hasSize {
			// size-less OBU: only valid to end of buffer in this profile.
			res.add(model.NewError(model.CodeScanCorrupt, "scan", obuName(obuType)).
				WithBytes(model.ByteRange{Start: hdrStart, End: int64(len(data))}).
				WithFailByte(hdrStart).
				WithDetail("OBU at %d has no size field; end boundary unconfirmed", hdrStart))
			// Treat rest of buffer as an unconfirmed trailing unit.
			res.addUnit(Unit{
				Codec: CodecAV1, Kind: KindFrame, Name: obuName(obuType),
				Start: hdrStart, HeaderLen: int(headerLen), PayloadStart: hdrStart + headerLen,
				End: int64(len(data)), Complete: false, Truncated: true,
			})
			off = int64(len(data))
			break
		}
		size, n, ok := readLEB128(data, off+headerLen)
		if !ok {
			res.add(model.NewError(model.CodeScanTruncated, "scan", obuName(obuType)).
				WithBytes(model.ByteRange{Start: hdrStart, End: int64(len(data))}).
				WithFailByte(off + headerLen).
				WithDetail("OBU size field is incomplete"))
			res.addUnit(Unit{
				Codec: CodecAV1, Kind: KindFrame, Name: obuName(obuType),
				Start: hdrStart, HeaderLen: int(headerLen), PayloadStart: hdrStart + headerLen,
				End: int64(len(data)), Complete: false, Truncated: true,
			})
			off = int64(len(data))
			break
		}
		payloadStart := off + headerLen + int64(n)
		end := payloadStart + int64(size)
		if end > int64(len(data)) {
			res.add(model.NewError(model.CodeScanTruncated, "scan", obuName(obuType)).
				WithBytes(model.ByteRange{Start: hdrStart, End: int64(len(data))}).
				WithFailByte(int64(len(data))).
				WithDeviations(0, end-int64(len(data))).
				WithDetail("OBU declares %d payload bytes but only %d remain", size, int64(len(data))-payloadStart))
			res.addUnit(Unit{
				Codec: CodecAV1, Kind: KindFrame, Name: obuName(obuType),
				Start: hdrStart, HeaderLen: int(headerLen) + n, PayloadStart: payloadStart,
				End: int64(len(data)), Complete: false, Truncated: true,
			})
			off = int64(len(data))
			break
		}
		kind, name, key := classifyOBU(obuType)
		u := Unit{
			Codec:        CodecAV1,
			Kind:         kind,
			Name:         name,
			Start:        hdrStart,
			HeaderLen:    int(headerLen) + n,
			PayloadStart: payloadStart,
			End:          end,
			Keyframe:     key,
			Complete:     true,
		}
		res.addUnit(u)
		off = end
	}
	if !seenAny && len(data) > 0 {
		res.add(model.NewError(model.CodeScanNoUnit, "scan", "obu").
			WithBytes(model.ByteRange{Start: 0, End: int64(len(data))}).
			WithFailByte(0).
			WithDetail("no OBU found in %d bytes", len(data)))
	}
	res.finish()
	return res
}

func looksLikeOBUHeader(data []byte, off int64) bool {
	if off >= int64(len(data)) {
		return false
	}
	b := data[off]
	if b&0x80 != 0 { // forbidden bit
		return false
	}
	obuType := (b >> 3) & 0x0f
	if obuType == 0 {
		return false
	}
	if b&0x02 == 0 {
		return false // require sized OBUs in this profile
	}
	if b&0x04 != 0 {
		if off+1 >= int64(len(data)) {
			return false
		}
		if data[off+1]&0x03 != 0 { // reserved bits must be zero
			return false
		}
	}
	return true
}

func resyncOBU(data []byte, from int64) int64 {
	for off := from; off < int64(len(data)); off++ {
		if looksLikeOBUHeader(data, off) {
			return off
		}
	}
	return -1
}

func readLEB128(data []byte, off int64) (uint64, int, bool) {
	var val uint64
	var shift uint
	for i := 0; i < 8; i++ {
		p := off + int64(i)
		if p >= int64(len(data)) {
			return 0, 0, false
		}
		b := data[p]
		val |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return val, i + 1, true
		}
		shift += 7
	}
	return 0, 0, false
}

func classifyOBU(t byte) (UnitKind, string, bool) {
	switch t {
	case obuSequenceHeader:
		return KindParameterSet, "obu-sequence-header", false
	case obuFrameHeader:
		return KindMetadata, "obu-frame-header", false
	case obuTileGroup:
		return KindTileGroup, "obu-tile-group", false
	case obuMetadata:
		return KindMetadata, "obu-metadata", false
	case obuFrame:
		return KindFrame, "obu-frame", false
	case obuRedundantFrameHdr:
		return KindMetadata, "obu-redundant-frame-header", false
	case obuTileList:
		return KindMetadata, "obu-tile-list", false
	case obuTemporalDelimiter:
		return KindMetadata, "obu-temporal-delimiter", false
	case obuPadding:
		return KindMetadata, "obu-padding", false
	default:
		return KindMetadata, "obu-reserved", false
	}
}

func obuName(t byte) string {
	_, name, _ := classifyOBU(t)
	return name
}
