package scan

import (
	"bytes"
	"testing"
)

// nalStream builds an Annex-B buffer from raw NAL payloads.
func nalStream(nalus ...[]byte) []byte {
	var buf bytes.Buffer
	for _, n := range nalus {
		buf.Write([]byte{0, 0, 0, 1})
		buf.Write(n)
	}
	return buf.Bytes()
}

func TestScanH264OffsetsAndKinds(t *testing.T) {
	sps := []byte{0x67, 0x64, 0x00, 0x1f, 0xac}
	pps := []byte{0x68, 0xee, 0x3c, 0x80}
	idr := append([]byte{0x65}, bytes.Repeat([]byte{0x88}, 16)...)
	slice := append([]byte{0x41}, bytes.Repeat([]byte{0x9a}, 12)...)

	data := nalStream(sps, pps, idr, slice, []byte{0x0a})
	res := Scan(data, Config{Codec: CodecH264})

	if len(res.Units) != 5 {
		t.Fatalf("units=%d want 5 (%+v)", len(res.Units), res.Units)
	}
	// Every unit must start on a start code that really exists at that offset.
	for _, u := range res.Units {
		if !bytes.HasPrefix(data[u.Start:], []byte{0, 0, 0, 1}) {
			t.Errorf("unit %d start %d is not a start code", u.Ordinal, u.Start)
		}
		if u.End > int64(len(data)) || u.Start >= u.End {
			t.Errorf("unit %d has invalid range %v", u.Ordinal, u.Bytes())
		}
	}
	if res.Units[0].Kind != KindParameterSet || res.Units[0].Name != "sps" {
		t.Errorf("unit0 = %+v", res.Units[0])
	}
	if res.Units[2].Kind != KindFrame || !res.Units[2].Keyframe {
		t.Errorf("IDR not classified as keyframe: %+v", res.Units[2])
	}
	if res.Frames != 2 || res.Keyframes != 1 {
		t.Errorf("frames=%d keyframes=%d", res.Frames, res.Keyframes)
	}
	// The explicit end-of-sequence NAL makes the previous slice provable;
	// the terminator itself is not a frame.
	last := res.Units[len(res.Units)-1]
	if last.Kind != KindEndOfStream || !last.Complete {
		t.Errorf("tail EOS unit mishandled: %+v", last)
	}
	if res.Units[3].Truncated {
		t.Errorf("slice before EOS must be complete: %+v", res.Units[3])
	}
}

func TestScanH264ThreeByteStartCodes(t *testing.T) {
	data := []byte{0, 0, 1, 0x67, 0x42, 0, 0, 1, 0x68, 0xce, 0, 0, 0, 1, 0x65, 0x88, 0x80, 0, 0, 0, 1, 0x0a}
	res := Scan(data, Config{Codec: CodecH264})
	if len(res.Units) != 4 {
		t.Fatalf("units=%d want 4: %+v", len(res.Units), res.Units)
	}
	if res.Units[2].Start != 10 || res.Units[2].HeaderLen != 4 || res.Units[2].PayloadStart != 14 {
		t.Errorf("4-byte start code mishandled: %+v", res.Units[2])
	}
}

func TestScanContinuesPastCorruptUnit(t *testing.T) {
	// Middle NAL has forbidden_zero_bit set; scanner must still find the IDR.
	data := nalStream(
		[]byte{0x67, 0x64, 0x00},
		[]byte{0x80, 0x11, 0x22}, // corrupt header
		append([]byte{0x65}, bytes.Repeat([]byte{0x77}, 8)...),
		append([]byte{0x41}, bytes.Repeat([]byte{0x55}, 4)...),
	)
	res := Scan(data, Config{Codec: CodecH264})
	if len(res.Units) != 4 {
		t.Fatalf("units=%d want 4", len(res.Units))
	}
	if !res.Units[1].Corrupt {
		t.Error("unit 1 should be corrupt")
	}
	if res.Keyframes != 1 {
		t.Errorf("keyframes=%d want 1", res.Keyframes)
	}
	if len(res.Findings) == 0 {
		t.Fatal("expected a corrupt finding")
	}
	found := false
	for _, e := range res.Findings {
		if e.Code == "SCAN_CORRUPT_UNIT" {
			found = true
			if e.Bytes == nil || e.Bytes.Start != res.Units[1].Start {
				t.Errorf("corrupt finding wrong range: %+v", e)
			}
		}
	}
	if !found {
		t.Error("no SCAN_CORRUPT_UNIT finding")
	}
}

func TestScanH265KeyframeTypes(t *testing.T) {
	vps := []byte{0x40, 0x01, 0x0c}
	sps := []byte{0x42, 0x01, 0x01}
	pps := []byte{0x44, 0x01, 0xc0}
	idr := append([]byte{0x26, 0x01}, bytes.Repeat([]byte{0xaa}, 10)...)  // type 19
	trail := append([]byte{0x02, 0x01}, bytes.Repeat([]byte{0xbb}, 6)...) // type 1
	data := nalStream(vps, sps, pps, idr, trail, []byte{0x48, 0x01})
	res := Scan(data, Config{Codec: CodecH265})
	if res.Frames != 2 || res.Keyframes != 1 {
		t.Fatalf("frames=%d keyframes=%d", res.Frames, res.Keyframes)
	}
	if !res.Units[3].Keyframe {
		t.Errorf("IDR type 19 not keyframe: %+v", res.Units[3])
	}
}

func TestScanAV1SizedOBUs(t *testing.T) {
	// sequence header OBU: type 1, has_size -> (1<<3)|0x02 = 0x0a
	var buf []byte
	appendOBU := func(typ byte, payload []byte) {
		buf = append(buf, typ<<3|0x02)
		n := len(payload)
		for {
			b := byte(n & 0x7f)
			n >>= 7
			if n > 0 {
				buf = append(buf, b|0x80)
			} else {
				buf = append(buf, b)
				break
			}
		}
		buf = append(buf, payload...)
	}
	appendOBU(obuSequenceHeader, []byte{0x0a, 0x0b})
	appendOBU(obuFrame, []byte{0x11, 0x22, 0x33})
	appendOBU(obuTileGroup, []byte{0x44, 0x55})

	res := Scan(buf, Config{Codec: CodecAV1})
	if len(res.Units) != 3 {
		t.Fatalf("units=%d want 3: %+v", len(res.Units), res.Units)
	}
	if res.Units[0].PayloadStart != 2 { // header + 1-byte size
		t.Errorf("payload start=%d", res.Units[0].PayloadStart)
	}
	if res.Units[1].End != res.Units[2].Start {
		t.Error("OBU boundaries are not contiguous")
	}
}

func TestScanAV1TruncatedPayloadNotIndexed(t *testing.T) {
	// header says 10 bytes payload but only 2 follow.
	buf := []byte{byte(obuFrame<<3) | 0x02, 0x0a, 0x01, 0x02}
	res := Scan(buf, Config{Codec: CodecAV1})
	if len(res.Units) != 1 || !res.Units[0].Truncated {
		t.Fatalf("expected one truncated unit: %+v", res.Units)
	}
	if res.Frames != 0 {
		t.Errorf("truncated OBU must not count as a frame, got %d", res.Frames)
	}
}

func TestScanLimitIsExplicitFailure(t *testing.T) {
	data := nalStream(append([]byte{0x65}, bytes.Repeat([]byte{0}, 200)...))
	res, err := ScanReader(bytes.NewReader(data), Config{Codec: CodecH264, MaxBytes: 16})
	if err == nil {
		t.Fatal("expected limit error")
	}
	if len(res.Findings) != 1 || res.Findings[0].Code != "SCAN_LIMIT_EXCEEDED" {
		t.Fatalf("findings=%+v", res.Findings)
	}
}

func TestScanNoUnits(t *testing.T) {
	res := Scan([]byte("not a stream"), Config{Codec: CodecH264})
	if len(res.Findings) == 0 || res.Findings[0].Code != "SCAN_NO_UNIT" {
		t.Fatalf("findings=%+v", res.Findings)
	}
}

func TestScanIsDeterministic(t *testing.T) {
	data := nalStream(
		[]byte{0x67, 0x64, 0x00},
		append([]byte{0x65}, bytes.Repeat([]byte{0x77}, 8)...),
		append([]byte{0x41}, bytes.Repeat([]byte{0x55}, 4)...),
	)
	a := Scan(data, Config{Codec: CodecH264})
	b := Scan(data, Config{Codec: CodecH264})
	if len(a.Findings) != len(b.Findings) {
		t.Fatalf("finding count differs: %d vs %d", len(a.Findings), len(b.Findings))
	}
	for i := range a.Findings {
		if a.Findings[i].Digest() != b.Findings[i].Digest() {
			t.Fatalf("digest %d differs between identical runs", i)
		}
	}
}

func TestH264NonIDRIsNotKeyframe(t *testing.T) {
	// nal_ref_idc=3 on a type-1 slice is still not a keyframe.
	data := nalStream(
		append([]byte{0x61}, bytes.Repeat([]byte{0x99}, 6)...),
		[]byte{0x0a},
	)
	res := Scan(data, Config{Codec: CodecH264})
	if res.Units[0].Keyframe {
		t.Fatalf("non-IDR slice treated as keyframe: %+v", res.Units[0])
	}
	if res.Keyframes != 0 {
		t.Fatalf("keyframes=%d want 0", res.Keyframes)
	}
}

func TestH264StartCodeNoNALHeader(t *testing.T) {
	data := []byte{0, 0, 0, 1}
	res := Scan(data, Config{Codec: CodecH264})
	if len(res.Units) != 1 || !res.Units[0].Corrupt {
		t.Fatalf("bare start code should be corrupt: %+v", res.Units)
	}
}
