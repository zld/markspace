package bitstream

import (
	"strings"
	"testing"

	"mediasync/internal/fault"
)

// --- helpers to build synthetic streams -----------------------------------

// rbspBitWriter is a tiny MSB-first writer used to fabricate slice headers.
type rbspBitWriter struct {
	bits []int
}

func (w *rbspBitWriter) put(n, v int) *rbspBitWriter {
	for i := n - 1; i >= 0; i-- {
		w.bits = append(w.bits, (v>>uint(i))&1)
	}
	return w
}

func (w *rbspBitWriter) ue(v int) *rbspBitWriter {
	x := v + 1
	n := 0
	for t := x; t > 1; t >>= 1 {
		n++
	}
	for i := 0; i < n; i++ {
		w.bits = append(w.bits, 0)
	}
	for i := n; i >= 0; i-- {
		w.bits = append(w.bits, (x>>uint(i))&1)
	}
	return w
}

func (w *rbspBitWriter) bytes() []byte {
	out := make([]byte, (len(w.bits)+7)/8)
	for i, b := range w.bits {
		if b == 1 {
			out[i/8] |= 1 << (7 - uint(i%8))
		}
	}
	return out
}

func h264IDR(firstMB int) []byte {
	w := &rbspBitWriter{}
	w.ue(firstMB).ue(2).ue(0)
	return append([]byte{0x65}, append(w.bytes(), 0x80)...)
}

func h264P(firstMB int) []byte {
	w := &rbspBitWriter{}
	w.ue(firstMB).ue(0).ue(0)
	return append([]byte{0x41}, append(w.bytes(), 0x80)...)
}

func annexB(units ...[]byte) []byte {
	var out []byte
	for _, u := range units {
		out = append(out, 0, 0, 0, 1)
		out = append(out, u...)
	}
	return out
}

func kinds(rep fault.Report) map[fault.Kind]int {
	m := map[fault.Kind]int{}
	for _, f := range rep.Faults {
		m[f.Kind]++
	}
	return m
}

// --- H.264 ----------------------------------------------------------------

func TestH264ScanFramesAndKeyframes(t *testing.T) {
	stream := annexB(
		[]byte{0x67, 0x42, 0x00, 0x1e}, // SPS
		[]byte{0x68, 0xce, 0x38, 0x80}, // PPS
		h264IDR(0),
		h264P(0), h264P(8), // two slices of one picture
		h264P(0),
		h264IDR(0),
	)
	res, err := Scan(CodecH264, stream, int64(len(stream)))
	if err != nil {
		t.Fatal(err)
	}
	if res.Frames != 4 {
		t.Fatalf("frames = %d, want 4", res.Frames)
	}
	if res.Keyframes != 2 {
		t.Fatalf("keyframes = %d, want 2", res.Keyframes)
	}
	if len(res.Units) != 7 {
		t.Fatalf("units = %d, want 7", len(res.Units))
	}
	if len(res.Faults.Faults) != 0 {
		t.Fatalf("unexpected faults: %+v", res.Faults.Faults)
	}
	for i, u := range res.Units {
		if u.Index != i || !u.Complete {
			t.Fatalf("unit %d not complete or badly indexed: %+v", i, u)
		}
		if i > 0 && u.Start < res.Units[i-1].End {
			t.Fatalf("overlapping extents at unit %d", i)
		}
	}
}

func TestH264TruncationReportsByteRangeAndKeepsPrefix(t *testing.T) {
	stream := annexB([]byte{0x67, 0x42}, h264IDR(0), h264P(0), h264P(0))
	cut := stream[:len(stream)-3]
	res, _ := Scan(CodecH264, cut, int64(len(stream)))
	if res.Frames != 2 {
		t.Fatalf("confirmed frames = %d, want 2", res.Frames)
	}
	m := kinds(res.Faults)
	if m[fault.KindTruncatedSegment] != 1 {
		t.Fatalf("expected one truncated-segment, got %v", m)
	}
	for _, f := range res.Faults.Faults {
		if f.Kind == fault.KindTruncatedSegment && (f.Bytes == nil || f.Bytes.Start != int64(len(cut))) {
			t.Fatalf("truncation not located at cut point: %+v", f)
		}
	}
}

func TestH264ForbiddenBitStopsAtNextStartCode(t *testing.T) {
	bad := append([]byte{0xe5}, h264P(0)[1:]...)
	stream := annexB(h264IDR(0), bad, h264P(0))
	res, _ := Scan(CodecH264, stream, -1)
	m := kinds(res.Faults)
	if m[fault.KindForbiddenBit] != 1 {
		t.Fatalf("forbidden bit not reported: %v", m)
	}
	// Scanning must resume at the confirmed following start code.
	if res.Frames != 2 {
		t.Fatalf("frames after resync = %d, want 2", res.Frames)
	}
	last := res.Units[len(res.Units)-1]
	if !last.Complete {
		t.Fatalf("post-damage unit should be complete: %+v", last)
	}
}

func TestH264NoStartCode(t *testing.T) {
	res, _ := Scan(CodecH264, []byte{1, 2, 3, 4, 5, 6, 7}, 7)
	if kinds(res.Faults)[fault.KindIncompleteHeader] != 1 {
		t.Fatalf("expected incomplete-header: %+v", res.Faults.Faults)
	}
	if res.Frames != 0 {
		t.Fatal("no frames should be counted")
	}
}

func TestH265Scan(t *testing.T) {
	// H.265 NAL header: forbidden(1) type(6) layer(6) tid+1(3).
	sps := []byte{0x42, 0x01, 0x01, 0x00}
	idr := []byte{0x26, 0x01, 0xaf, 0x00} // type 19 IRAP
	trail := []byte{0x02, 0x01, 0xd0, 0x00}
	stream := annexB(sps, idr, trail, trail)
	res, err := Scan(CodecH265, stream, int64(len(stream)))
	if err != nil {
		t.Fatal(err)
	}
	if res.Frames != 3 || res.Keyframes != 1 {
		t.Fatalf("frames=%d keyframes=%d", res.Frames, res.Keyframes)
	}
	if res.Units[1].TypeName != "idr-w-radl" {
		t.Fatalf("type name = %q", res.Units[1].TypeName)
	}
}

func TestH265ZeroTemporalID(t *testing.T) {
	stream := annexB([]byte{0x42, 0x01, 0x01}, []byte{0x02, 0x00, 0x00})
	res, _ := Scan(CodecH265, stream, -1)
	if kinds(res.Faults)[fault.KindIncompleteHeader] != 1 {
		t.Fatalf("temporal_id zero not reported: %+v", res.Faults.Faults)
	}
}

// --- AV1 ------------------------------------------------------------------

func av1OBU(typ int, payload []byte, withSize bool) []byte {
	hdr := byte(typ)<<3 | 0x00
	if withSize {
		hdr |= 0x02
	}
	out := []byte{hdr}
	if withSize {
		n := len(payload)
		for {
			b := byte(n & 0x7f)
			n >>= 7
			if n > 0 {
				out = append(out, b|0x80)
			} else {
				out = append(out, b)
				break
			}
		}
	}
	return append(out, payload...)
}

func seqPayload(still bool) []byte {
	w := &rbspBitWriter{}
	w.put(3, 0) // seq_profile
	if still {
		w.put(1, 1)
	} else {
		w.put(1, 0)
	}
	w.put(1, 0) // reduced_still_picture_header
	return append(w.bytes(), make([]byte, 4)...)
}

func framePayload(keyframe bool) []byte {
	w := &rbspBitWriter{}
	w.put(1, 0) // show_existing_frame
	if keyframe {
		w.put(2, 0)
	} else {
		w.put(2, 1)
	}
	w.put(1, 1) // show_frame
	return append(w.bytes(), 0xaa)
}

func TestAV1ScanOBUsAndKeyframes(t *testing.T) {
	stream := append([]byte{}, av1OBU(OBUTemporalDelim, nil, true)...)
	stream = append(stream, av1OBU(OBUSequenceHeader, seqPayload(false), true)...)
	stream = append(stream, av1OBU(OBUFrame, framePayload(true), true)...)
	stream = append(stream, av1OBU(OBUFrame, framePayload(false), true)...)
	stream = append(stream, av1OBU(OBUFrame, framePayload(false), true)...)
	res, err := Scan(CodecAV1, stream, int64(len(stream)))
	if err != nil {
		t.Fatal(err)
	}
	if res.Frames != 3 || res.Keyframes != 1 {
		t.Fatalf("frames=%d keyframes=%d faults=%+v", res.Frames, res.Keyframes, res.Faults.Faults)
	}
	if res.Units[1].TypeName != "sequence-header" {
		t.Fatalf("obu type name = %q", res.Units[1].TypeName)
	}
}

func TestAV1TruncatedOBU(t *testing.T) {
	stream := append([]byte{}, av1OBU(OBUSequenceHeader, seqPayload(true), true)...)
	stream = append(stream, av1OBU(OBUFrame, framePayload(true), true)...)
	stream = append(stream, av1OBU(OBUFrame, framePayload(false), true)...)
	// Fragment the last OBU mid-payload.
	stream = stream[:len(stream)-1]
	res, _ := Scan(CodecAV1, stream, int64(len(stream)))
	if kinds(res.Faults)[fault.KindTruncatedSegment] != 1 {
		t.Fatalf("truncated OBU not reported: %+v", res.Faults.Faults)
	}
	if res.Frames != 1 || res.Keyframes != 1 {
		t.Fatalf("complete frames before damage = %d (keys %d)", res.Frames, res.Keyframes)
	}
	last := res.Units[len(res.Units)-1]
	if last.Complete {
		t.Fatalf("damaged unit must not be marked complete: %+v", last)
	}
}

func TestAV1MissingSizeAndOverlongLength(t *testing.T) {
	res, _ := Scan(CodecAV1, av1OBU(OBUMetadata, []byte{1, 2}, false), -1)
	if kinds(res.Faults)[fault.KindIllegalLength] != 1 {
		t.Fatalf("size-less OBU not reported: %+v", res.Faults.Faults)
	}
	overlong := []byte{byte(OBUMetadata)<<3 | 0x02, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x00}
	res, _ = Scan(CodecAV1, overlong, -1)
	if kinds(res.Faults)[fault.KindIllegalLength] != 1 {
		t.Fatalf("over-long LEB128 not reported: %+v", res.Faults.Faults)
	}
}

func TestAV1FrameBeforeSequenceHeader(t *testing.T) {
	res, _ := Scan(CodecAV1, av1OBU(OBUFrame, framePayload(true), true), -1)
	if kinds(res.Faults)[fault.KindMissingAnchor] != 1 {
		t.Fatalf("frame before seq header not reported: %+v", res.Faults.Faults)
	}
}

func TestScanRejectsUnknownCodec(t *testing.T) {
	_, err := Scan("mpeg2", nil, -1)
	if err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("err = %v", err)
	}
}

func TestTruncatedTailMarksLastUnitIncomplete(t *testing.T) {
	stream := annexB([]byte{0x67, 0x42}, h264IDR(0), h264P(0), h264P(0))
	cut := stream[:len(stream)-3]
	res, _ := Scan(CodecH264, cut, int64(len(stream)))
	if res.DamagedFrom != int64(len(cut)) {
		t.Fatalf("damaged boundary = %d, want %d", res.DamagedFrom, len(cut))
	}
	last := res.Units[len(res.Units)-1]
	if last.Complete {
		t.Fatalf("trailing unit must be incomplete: %+v", last)
	}
	// The trailing unit's payload ends exactly at the cut; the damage is the
	// missing tail after it, so the boundary coincides with its end.
	if res.InDamagedRegion(last.Start, last.End) {
		t.Fatal("unit ending exactly at the boundary is fully confirmed")
	}
	if res.DamagedFrom != last.End {
		t.Fatalf("boundary %d should equal last unit end %d", res.DamagedFrom, last.End)
	}
	if res.InDamagedRegion(res.Units[0].Start, res.Units[0].End) {
		t.Fatal("fully confirmed early unit must not be in the damaged region")
	}
	// A complete stream reports no damaged region.
	full, _ := Scan(CodecH264, stream, int64(len(stream)))
	if full.DamagedFrom != -1 || full.InDamagedRegion(0, 1) {
		t.Fatalf("complete stream flagged damaged: %d", full.DamagedFrom)
	}
}
