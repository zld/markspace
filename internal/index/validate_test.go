package index

import (
	"bytes"
	"testing"

	"github.com/abema/go-mp4"
	"github.com/pion/rtp"

	"medialint/internal/model"
	"medialint/internal/scan"
)

// buildAVCConfig marshals a minimal but valid avcC record with no parameter
// sets, which exercises the go-mp4 parser without needing SPS internals.
func buildAVCConfig(t *testing.T) []byte {
	t.Helper()
	// ConfigurationVersion=1, High Profile=100, Compat=0, Level=31,
	// LengthSizeMinusOne=3, one SPS, one PPS, then the high-profile
	// extension fields (chroma format, bit depths, no SPS ext).
	rec := []byte{
		1, 100, 0x00, 31, 0xff, 0xe1, 0x00, 0x01, 0x67,
		0x01, 0x00, 0x01, 0x68,
		0xfd, 0xf8, 0xf8, 0x00,
	}
	if _, _, err := mp4.UnmarshalAny(bytes.NewReader(rec), mp4.BoxTypeAvcC(), uint64(len(rec)), mp4.Context{}); err != nil {
		t.Fatalf("test avcC is not valid: %v", err)
	}
	return rec
}

func buildRTPPacket(t *testing.T, ssrc uint32, seq uint16, payload []byte) []byte {
	t.Helper()
	pkt := &rtp.Packet{
		Header:  rtp.Header{Version: 2, SequenceNumber: seq, SSRC: ssrc, Timestamp: uint32(seq) * 90000},
		Payload: payload,
	}
	raw, err := pkt.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// stream builds a scan result with n complete frames; every third is a key.
func streamPayload() []byte {
	var b bytes.Buffer
	write := func(nal []byte) {
		b.Write([]byte{0, 0, 0, 1})
		b.Write(nal)
	}
	for i := 0; i < 6; i++ {
		nalType := byte(0x41)
		if i%3 == 0 {
			nalType = 0x65
		}
		write(append([]byte{nalType}, bytes.Repeat([]byte{byte(i), 0x11}, 8)...))
	}
	write([]byte{0x0a}) // EOS terminator makes the last slice provable
	return b.Bytes()
}

func newScan(t *testing.T, data []byte) scan.Result {
	t.Helper()
	return scan.Scan(data, scan.Config{Codec: scan.CodecH264})
}

func goodIndex(t *testing.T, sc scan.Result) Index {
	t.Helper()
	idx := Index{Config: &ConfigRecord{Kind: ConfigAVC, Payload: buildAVCConfig(t)}}
	frames := sc.FramesList()
	for i, u := range frames {
		typ := FrameDelta
		if u.Keyframe {
			typ = FrameKey
		}
		idx.Entries = append(idx.Entries, Entry{Ordinal: i, Range: u.Bytes(), Type: typ})
	}
	return idx
}

func codes(errs []*model.Error) map[model.Code]int {
	m := map[model.Code]int{}
	for _, e := range errs {
		m[e.Code]++
	}
	return m
}

func TestValidateGoodIndexHasNoFindings(t *testing.T) {
	data := streamPayload()
	sc := newScan(t, data)
	idx := goodIndex(t, sc)
	res := Validate(idx, sc, Options{RequireKeyframeStart: false})
	if len(res.Findings) != 0 {
		t.Fatalf("unexpected findings: %v", res.Findings)
	}
}

func TestValidateOutOfRange(t *testing.T) {
	data := streamPayload()
	sc := newScan(t, data)
	idx := goodIndex(t, sc)
	idx.Entries = append(idx.Entries, Entry{Ordinal: 99, Range: model.ByteRange{Start: sc.Size - 4, End: sc.Size + 10}, Type: FrameKey})
	res := Validate(idx, sc, Options{AllowMissing: true})
	if codes(res.Findings)[model.CodeIndexOutOfRange] == 0 {
		t.Fatalf("expected out-of-range finding: %v", res.Findings)
	}
}

func TestValidateDuplicateAndOrder(t *testing.T) {
	data := streamPayload()
	sc := newScan(t, data)
	idx := goodIndex(t, sc)
	// Reverse two entries: byte offsets now go backwards.
	idx.Entries[1], idx.Entries[2] = idx.Entries[2], idx.Entries[1]
	res := Validate(idx, sc, Options{AllowMissing: true})
	if codes(res.Findings)[model.CodeIndexOrder] == 0 {
		t.Fatalf("expected order violation, got %v", res.Findings)
	}

	// Re-index an already-indexed range under a new ordinal: a duplicate.
	idx = goodIndex(t, sc)
	idx.Entries = append(idx.Entries, Entry{
		Ordinal: 50, Range: idx.Entries[1].Range, Type: FrameDelta,
	})
	res = Validate(idx, sc, Options{AllowMissing: true})
	c := codes(res.Findings)
	if c[model.CodeIndexDuplicate] == 0 {
		t.Fatalf("expected duplicate, got %v", res.Findings)
	}
}

func TestValidateMissingEntry(t *testing.T) {
	data := streamPayload()
	sc := newScan(t, data)
	idx := goodIndex(t, sc)
	idx.Entries = append(idx.Entries[:2], idx.Entries[3:]...)
	res := Validate(idx, sc, Options{})
	if len(res.Missing) == 0 {
		t.Fatal("expected missing frames")
	}
	if codes(res.Findings)[model.CodeIndexMissing] == 0 {
		t.Fatalf("expected missing finding: %v", res.Findings)
	}
	if len(res.Affected) == 0 {
		t.Fatal("missing entries must contribute an affected range")
	}
}

func TestValidateFrameTypeMismatch(t *testing.T) {
	data := streamPayload()
	sc := newScan(t, data)
	idx := goodIndex(t, sc)
	// Claim the IDR at ordinal 0 is a delta frame.
	idx.Entries[0].Type = FrameDelta
	res := Validate(idx, sc, Options{})
	if codes(res.Findings)[model.CodeIndexFrameType] == 0 {
		t.Fatalf("expected frame type mismatch: %v", res.Findings)
	}
}

func TestValidateRequiresKeyframeStart(t *testing.T) {
	data := streamPayload()
	sc := newScan(t, data)
	idx := goodIndex(t, sc)
	idx.Entries[0].Range = sc.FramesList()[1].Bytes() // drop keyframe
	idx.Entries = idx.Entries[1:]
	res := Validate(idx, sc, Options{RequireKeyframeStart: true, AllowMissing: true})
	if codes(res.Findings)[model.CodeIndexNotKeyframe] == 0 {
		t.Fatalf("expected no-keyframe finding: %v", res.Findings)
	}
}

func TestValidateConfigRecord(t *testing.T) {
	sc := newScan(t, streamPayload())
	idx := goodIndex(t, sc)
	idx.Config.Payload = []byte{0xff, 0x00} // wrong version
	res := Validate(idx, sc, Options{})
	if codes(res.Findings)[model.CodeIndexConfigRecord] == 0 {
		t.Fatalf("expected config record finding: %v", res.Findings)
	}
}

func TestValidateSourceRecords(t *testing.T) {
	data := streamPayload()
	sc := newScan(t, data)
	idx := goodIndex(t, sc)
	payload := []byte{0xde, 0xad, 0xbe, 0xef}
	packet := buildRTPPacket(t, 0x11223344, 100, payload)
	idx.Entries[0].Source = &SourceRef{
		SSRC: 0x11223344, SequenceNumber: 100,
		Payload: model.ByteRange{Start: 0, End: int64(len(payload))},
		Packet:  packet,
	}
	idx.SourceSize = 1 << 20
	res := Validate(idx, sc, Options{})
	if len(res.Findings) != 0 {
		t.Fatalf("valid source produced findings: %v", res.Findings)
	}

	// Corrupt the index's copy of the sequence number.
	idx.Entries[0].Source.SequenceNumber = 101
	res = Validate(idx, sc, Options{})
	if codes(res.Findings)[model.CodeIndexSourceSeq] == 0 {
		t.Fatalf("expected source seq finding: %v", res.Findings)
	}

	// Byte range beyond the source.
	idx.Entries[0].Source.SequenceNumber = 100
	idx.SourceSize = 2
	res = Validate(idx, sc, Options{})
	if codes(res.Findings)[model.CodeIndexSourceBytes] == 0 {
		t.Fatalf("expected source byte finding: %v", res.Findings)
	}
}

func TestValidateSourceSequenceWrap(t *testing.T) {
	entries := []Entry{
		{Ordinal: 0, Source: &SourceRef{SSRC: 1, SequenceNumber: 65534, Payload: model.ByteRange{Start: 0, End: 4}}},
		{Ordinal: 1, Source: &SourceRef{SSRC: 1, SequenceNumber: 65535, Payload: model.ByteRange{Start: 4, End: 8}}},
		{Ordinal: 2, Source: &SourceRef{SSRC: 1, SequenceNumber: 0, Payload: model.ByteRange{Start: 8, End: 12}}},
		{Ordinal: 3, Source: &SourceRef{SSRC: 1, SequenceNumber: 1, Payload: model.ByteRange{Start: 12, End: 16}}},
	}
	if errs := ValidateSourceSequence(entries); len(errs) != 0 {
		t.Fatalf("wrapping sequence reported as error: %v", errs)
	}
	entries[2].Source.SequenceNumber = 65534 // duplicate
	if errs := ValidateSourceSequence(entries); len(errs) == 0 {
		t.Fatal("duplicate sequence not reported")
	}
	entries[2].Source.SequenceNumber = 0
	entries[3].Source.SequenceNumber = 4 // forward gap is allowed (packet loss)
	if errs := ValidateSourceSequence(entries); len(errs) != 0 {
		t.Fatalf("forward gap should be tolerated: %v", errs)
	}
}

func TestAffectedRangesMerge(t *testing.T) {
	errs := []*model.Error{
		model.NewError(model.CodeIndexMissing, "index", "a").WithBytes(model.ByteRange{Start: 10, End: 20}),
		model.NewError(model.CodeIndexMissing, "index", "b").WithBytes(model.ByteRange{Start: 20, End: 30}),
		model.NewError(model.CodeIndexMissing, "index", "c").WithBytes(model.ByteRange{Start: 50, End: 60}),
	}
	got := affectedRanges(errs)
	if len(got) != 2 || got[0] != (model.ByteRange{Start: 10, End: 30}) || got[1] != (model.ByteRange{Start: 50, End: 60}) {
		t.Fatalf("affected=%v", got)
	}
}
