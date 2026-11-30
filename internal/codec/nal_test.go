package codec

import (
	"testing"

	"media-check/internal/fault"
)

func sc4() []byte { return []byte{0, 0, 0, 1} }

func h264Stream() []byte {
	var b []byte
	b = append(b, sc4()...)
	b = append(b, 0x67, 0x64, 0x00, 0x1f) // SPS
	b = append(b, sc4()...)
	b = append(b, 0x68, 0xee, 0x3c) // PPS
	b = append(b, sc4()...)
	b = append(b, 0x65, 0x88, 0x84) // IDR
	b = append(b, sc4()...)
	b = append(b, 0x41, 0x9a, 0x22) // non-IDR
	return b
}

func TestParseAnnexBH264(t *testing.T) {
	data := h264Stream()
	st, err := Parse(data, H264, Limit{})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Units) != 4 {
		t.Fatalf("units=%d", len(st.Units))
	}
	wantTypes := []UnitType{UnitParamSet, UnitParamSet, UnitKeyframe, UnitDelta}
	for i, u := range st.Units {
		if u.Type != wantTypes[i] {
			t.Fatalf("unit %d type=%v want %v", i, u.Type, wantTypes[i])
		}
	}
	// Offsets must be byte-exact and contiguous.
	var expect int64
	for _, u := range st.Units {
		if u.Offset != expect {
			t.Fatalf("unit %d offset=%d want %d", u.Index, u.Offset, expect)
		}
		expect = u.End()
	}
	if expect != int64(len(data)) {
		t.Fatalf("coverage %d/%d", expect, len(data))
	}
	last := st.Units[3]
	if _, ok := st.ContainingUnit(last.Offset + 1); !ok {
		t.Fatal("containing unit")
	}
	if _, ok := st.UnitAt(last.Offset, last.Size); !ok {
		t.Fatal("unit at exact range")
	}
	if kf := st.Keyframes(); len(kf) != 1 || kf[0].Code != 5 {
		t.Fatalf("keyframes=%v", kf)
	}
}

func TestParseAnnexBBadHeader(t *testing.T) {
	data := []byte{0, 0, 0, 1, 0xe5, 0x88} // forbidden bit set
	_, err := Parse(data, H264, Limit{})
	fe, ok := fault.From(err)
	if !ok || fe.Code != fault.CodeStreamBadHeader {
		t.Fatalf("err=%v", err)
	}
	if fe.Offset != 4 {
		t.Fatalf("offset=%d want 4", fe.Offset)
	}
}

func TestParseAnnexBBadUnitType(t *testing.T) {
	data := []byte{0, 0, 0, 1, 0x1f, 0x88} // nal type 31
	_, err := Parse(data, H264, Limit{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeStreamBadUnit || fe.Offset != 4 {
		t.Fatalf("err=%v", err)
	}
}

func TestParseAnnexBTruncated(t *testing.T) {
	data := []byte{0, 0, 0, 1, 0x67, 0x11, 0, 0, 0, 1}
	_, err := Parse(data, H264, Limit{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeStreamTruncated || fe.Offset != 6 {
		t.Fatalf("err=%v", err)
	}
}

func TestParseAnnexBGarbagePrefix(t *testing.T) {
	data := []byte{0x42, 0, 0, 0, 1, 0x67, 0x11}
	_, err := Parse(data, H264, Limit{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeStreamBadHeader || fe.Offset != 0 {
		t.Fatalf("err=%v", err)
	}
}

func TestParseAnnexBNoStartCode(t *testing.T) {
	_, err := Parse([]byte{1, 2, 3}, H264, Limit{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeStreamBadHeader {
		t.Fatalf("err=%v", err)
	}
}

func TestParseEmpty(t *testing.T) {
	_, err := Parse(nil, H264, Limit{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeStreamEmpty {
		t.Fatalf("err=%v", err)
	}
}

func TestParseH265(t *testing.T) {
	var b []byte
	b = append(b, sc4()...)
	b = append(b, 0x40, 0x01, 0x0c) // VPS type 32, tid+1=1
	b = append(b, sc4()...)
	b = append(b, 0x42, 0x01, 0x01) // SPS type 33
	b = append(b, sc4()...)
	b = append(b, 0x26, 0x01, 0xaf) // IDR_W_RADL type 19
	b = append(b, sc4()...)
	b = append(b, 0x02, 0x01, 0xd0) // TRAIL_R type 1
	st, err := Parse(b, H265, Limit{})
	if err != nil {
		t.Fatal(err)
	}
	want := []UnitType{UnitParamSet, UnitParamSet, UnitKeyframe, UnitDelta}
	for i, u := range st.Units {
		if u.Type != want[i] {
			t.Fatalf("unit %d type=%v want %v", i, u.Type, want[i])
		}
	}
}

func TestParseH265TemporalIDZero(t *testing.T) {
	data := []byte{0, 0, 0, 1, 0x40, 0x00, 0x01}
	_, err := Parse(data, H265, Limit{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeStreamBadHeader || fe.Offset != 4 {
		t.Fatalf("err=%v", err)
	}
}

func obu(typ byte, payload []byte) []byte {
	out := []byte{typ<<3 | 0x02, byte(len(payload))}
	return append(out, payload...)
}

func av1Stream() []byte {
	seq := []byte{0x00, 0x00, 0x00} // profile 0, still 0, reduced 0
	key := []byte{0x10}             // show_existing 0, frame_type KEY, show 1
	delta := []byte{0x30}           // show_existing 0, frame_type INTER, show 1
	var b []byte
	b = append(b, obu(obuTemporalDelim, nil)...)
	b = append(b, obu(obuSequenceHeader, seq)...)
	b = append(b, obu(obuFrame, key)...)
	b = append(b, obu(obuFrame, delta)...)
	return b
}

func TestParseAV1OBU(t *testing.T) {
	data := av1Stream()
	st, err := Parse(data, AV1, Limit{})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Units) != 4 {
		t.Fatalf("units=%d", len(st.Units))
	}
	if !st.Units[1].ParamSet || st.Units[1].Code != obuSequenceHeader {
		t.Fatalf("seq unit=%+v", st.Units[1])
	}
	if !st.Units[2].Keyframe {
		t.Fatalf("key unit=%+v", st.Units[2])
	}
	if st.Units[2].Offset != int64(len(obu(obuTemporalDelim, nil))+len(obu(obuSequenceHeader, []byte{0, 0, 0}))) {
		t.Fatalf("key offset=%d", st.Units[2].Offset)
	}
	if st.Units[3].Type != UnitDelta {
		t.Fatalf("delta unit=%+v", st.Units[3])
	}
	if len(st.SeqHeader) == 0 {
		t.Fatal("sequence header bytes not retained")
	}
}

func TestParseAV1TruncatedOBU(t *testing.T) {
	data := append(obu(obuTemporalDelim, nil), 0x1a, 0x7f) // seq header claiming 127 bytes
	_, err := Parse(data, AV1, Limit{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeStreamTruncated || fe.Offset != 2 {
		t.Fatalf("err=%v", err)
	}
}

func TestParseAV1ReservedBit(t *testing.T) {
	_, err := Parse([]byte{0x13}, AV1, Limit{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeStreamBadHeader || fe.Offset != 0 {
		t.Fatalf("err=%v", err)
	}
}

func TestParseAV1FrameBeforeSequenceHeader(t *testing.T) {
	data := obu(obuFrame, []byte{0x10})
	_, err := Parse(data, AV1, Limit{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeStreamBadHeader || fe.Offset != 0 {
		t.Fatalf("err=%v", err)
	}
}

func TestParseLengthPrefixed(t *testing.T) {
	data := []byte{
		0, 0, 0, 2, 0x67, 0x11,
		0, 0, 0, 3, 0x65, 0x88, 0x84,
	}
	units, err := ParseLengthPrefixed(data, H264, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 2 || !units[1].Keyframe {
		t.Fatalf("units=%+v", units)
	}
	if units[0].Offset != 0 || units[1].Offset != 6 {
		t.Fatalf("offsets %d %d", units[0].Offset, units[1].Offset)
	}
}

func TestParseLengthPrefixedTruncated(t *testing.T) {
	data := []byte{0, 0, 0, 9, 0x65, 0x88}
	_, err := ParseLengthPrefixed(data, H264, 4)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeStreamTruncated || fe.Offset != 0 {
		t.Fatalf("err=%v", err)
	}
}

func TestOversizeInput(t *testing.T) {
	_, err := Parse(make([]byte, 64), H264, Limit{MaxBytes: 32})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeStreamOversize || fe.Offset != 32 {
		t.Fatalf("err=%v", err)
	}
}

func TestParseKind(t *testing.T) {
	for name, want := range map[string]Kind{"h264": H264, "avc": H264, "h265": H265, "hevc": H265, "av1": AV1} {
		got, err := ParseKind(name)
		if err != nil || got != want {
			t.Fatalf("%s -> %v %v", name, got, err)
		}
	}
	if _, err := ParseKind("vp9"); err == nil {
		t.Fatal("expected unsupported")
	}
}

func TestThreeByteStartCode(t *testing.T) {
	data := []byte{0, 0, 1, 0x67, 0x11, 0, 0, 1, 0x65, 0x22}
	st, err := Parse(data, H264, Limit{})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Units) != 2 || st.Units[0].HeaderSize != 3 || st.Units[1].Offset != 5 {
		t.Fatalf("units=%+v", st.Units)
	}
}
