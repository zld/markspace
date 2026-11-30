package segment

import (
	"bytes"
	"crypto/sha256"
	"testing"

	"media-check/internal/clock"
	"media-check/internal/codec"
	"media-check/internal/fault"
	"media-check/internal/index"
)

func makeStream(t *testing.T) (*codec.Stream, []byte) {
	t.Helper()
	sc := []byte{0, 0, 0, 1}
	var b []byte
	add := func(nal ...byte) {
		b = append(b, sc...)
		b = append(b, nal...)
	}
	add(0x67, 0x42, 0x00, 0x1e)       // SPS
	add(0x65, 0x88, 0x84, 0x21, 0x11) // IDR (unit 1)
	big := make([]byte, 2500)
	for i := range big {
		big[i] = byte(i % 251)
	}
	b = append(b, sc...)
	b = append(b, 0x41)
	b = append(b, big...)       // big delta, unit 2
	add(0x65, 0x88, 0x84, 0x22) // IDR (unit 3)
	add(0x41, 0x9a, 0x22)       // delta (unit 4)
	st, err := codec.Parse(b, codec.H264, codec.Limit{})
	if err != nil {
		t.Fatal(err)
	}
	return st, b
}

func build(t *testing.T) ([]Segment, *codec.Stream, []byte) {
	t.Helper()
	st, data := makeStream(t)
	ix := index.Build(st)
	if err := index.Validate(ix, st); err != nil {
		t.Fatal(err)
	}
	segs, err := BuildSegments(st, ix, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := AssignTiming(segs, map[int]clock.Ticks{1: 0, 3: 3000}, 6000); err != nil {
		t.Fatal(err)
	}
	if err := HashSegments(segs, data); err != nil {
		t.Fatal(err)
	}
	return segs, st, data
}

func TestBuildSegments(t *testing.T) {
	segs, st, data := build(t)
	if len(segs) != 2 {
		t.Fatalf("segments=%d", len(segs))
	}
	if segs[0].FirstUnit != 1 || segs[0].LastUnit != 2 {
		t.Fatalf("seg0 units %d..%d", segs[0].FirstUnit, segs[0].LastUnit)
	}
	if segs[1].FirstUnit != 3 || segs[1].LastUnit != 4 {
		t.Fatalf("seg1 units %d..%d", segs[1].FirstUnit, segs[1].LastUnit)
	}
	if segs[0].Offset != st.Units[1].Offset {
		t.Fatalf("seg0 offset=%d want %d", segs[0].Offset, st.Units[1].Offset)
	}
	if segs[0].End() != segs[1].Offset {
		t.Fatal("segments are not contiguous")
	}
	if segs[1].End() != st.Size {
		t.Fatal("segments do not cover the stream")
	}
	if segs[0].Duration != 3000 || segs[1].Duration != 3000 {
		t.Fatalf("durations=%d,%d", segs[0].Duration, segs[1].Duration)
	}
	if segs[0].SHA256 == segs[1].SHA256 {
		t.Fatal("distinct segments share a hash")
	}
	if !bytes.Equal(data[segs[0].Offset:segs[0].End()], data[segs[0].Offset:segs[0].End()]) {
		t.Fatal("sanity")
	}
}

func TestExportAndValidateRTP(t *testing.T) {
	segs, st, data := build(t)
	opts := Options{MTU: 600}
	if err := ExportRTP(segs, st, data, opts); err != nil {
		t.Fatal(err)
	}
	totalPackets := 0
	for _, s := range segs {
		if len(s.Packets) == 0 {
			t.Fatalf("segment %d has no packets", s.Index)
		}
		if err := ValidateRTP(s, st, data, opts); err != nil {
			t.Fatalf("segment %d: %v", s.Index, err)
		}
		totalPackets += len(s.Packets)
		// The large unit must be split.
		var covered int64
		for _, p := range s.Packets {
			if p.Size > opts.MTU {
				t.Fatalf("packet size %d exceeds MTU %d", p.Size, opts.MTU)
			}
			covered += int64(p.Size)
		}
		if covered != s.Size {
			t.Fatalf("segment %d covered %d of %d", s.Index, covered, s.Size)
		}
	}
	if totalPackets < 5 {
		t.Fatalf("expected several packets, got %d", totalPackets)
	}
	// Sequence numbers are globally contiguous.
	var prev uint16
	first := true
	for _, s := range segs {
		for _, p := range s.Packets {
			if !first && p.Sequence != prev+1 {
				t.Fatalf("sequence %d after %d", p.Sequence, prev)
			}
			prev = p.Sequence
			first = false
		}
	}
}

func TestRTPDeterministic(t *testing.T) {
	s1, st1, d1 := build(t)
	s2, st2, d2 := build(t)
	if err := ExportRTP(s1, st1, d1, Options{MTU: 500}); err != nil {
		t.Fatal(err)
	}
	if err := ExportRTP(s2, st2, d2, Options{MTU: 500}); err != nil {
		t.Fatal(err)
	}
	for i := range s1 {
		if s1[i].SHA256 != s2[i].SHA256 {
			t.Fatalf("segment %d hash differs between runs", i)
		}
		if len(s1[i].Packets) != len(s2[i].Packets) {
			t.Fatalf("segment %d packet count differs", i)
		}
		for j := range s1[i].Packets {
			if s1[i].Packets[j] != s2[i].Packets[j] {
				t.Fatalf("segment %d packet %d differs", i, j)
			}
		}
	}
}

func TestRTPSequenceGapDetected(t *testing.T) {
	segs, st, data := build(t)
	opts := Options{MTU: 600}
	if err := ExportRTP(segs, st, data, opts); err != nil {
		t.Fatal(err)
	}
	s := segs[0]
	s.Packets[1].Sequence += 2
	err := ValidateRTP(s, st, data, opts)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeSegmentRTPSequence {
		t.Fatalf("err=%v", err)
	}
	// Re-export for other checks.
	segs, st, data = build(t)
	_ = ExportRTP(segs, st, data, opts)
}

func TestRTPBoundaryInsideHeader(t *testing.T) {
	segs, st, data := build(t)
	opts := Options{MTU: 3}
	if err := ExportRTP(segs, st, data, opts); err != nil {
		t.Fatal(err)
	}
	s := segs[0]
	// Forge a packet that ends just after the start code, inside the NAL
	// header bytes.
	s.Packets = []Packet{
		{Sequence: 1, Offset: 0, Size: 5},
		{Sequence: 2, Offset: 5, Size: int(s.Size) - 5, Marker: true},
	}
	// Recompute hashes so only the boundary rule can fail.
	s.Packets[0].Hash = sha(s, data, 0, 5)
	s.Packets[1].Hash = sha(s, data, 5, int(s.Size))
	s.Packets[0].Timestamp = opts.StartTime
	err := ValidateRTP(s, st, data, opts)
	// Size 5 = start code (4) + one NAL header byte, which is a valid
	// boundary. Force an invalid one: split after the start code only.
	s.Packets = []Packet{
		{Sequence: 1, Offset: 0, Size: 2, Timestamp: opts.StartTime},
		{Sequence: 2, Offset: 2, Size: int(s.Size) - 2, Marker: true, Timestamp: opts.StartTime},
	}
	s.Packets[0].Hash = sha(s, data, 0, 2)
	s.Packets[1].Hash = sha(s, data, 2, int(s.Size))
	err = ValidateRTP(s, st, data, opts)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeSegmentRTPBoundary {
		t.Fatalf("err=%v", err)
	}
	if fe.Offset != s.Offset+2 {
		t.Fatalf("offset=%d want %d", fe.Offset, s.Offset+2)
	}
}

func sha(s Segment, data []byte, from, to int) [32]byte {
	return hashRange(data[s.Offset+int64(from) : s.Offset+int64(to)])
}

func TestRTPMissingBytesDetected(t *testing.T) {
	segs, st, data := build(t)
	opts := Options{MTU: 600}
	if err := ExportRTP(segs, st, data, opts); err != nil {
		t.Fatal(err)
	}
	s := segs[0]
	if len(s.Packets) < 2 {
		t.Fatalf("need at least 2 packets, have %d", len(s.Packets))
	}
	s.Packets = s.Packets[:len(s.Packets)-1]
	s.Packets[len(s.Packets)-1].Marker = true
	err := ValidateRTP(s, st, data, opts)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeSegmentRTPBoundary {
		t.Fatalf("err=%v", err)
	}
}

func TestRTPTamperedPayload(t *testing.T) {
	segs, st, data := build(t)
	opts := Options{MTU: 600}
	if err := ExportRTP(segs, st, data, opts); err != nil {
		t.Fatal(err)
	}
	s := segs[0]
	s.Packets[0].Hash[0] ^= 0xff
	err := ValidateRTP(s, st, data, opts)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeSegmentRTPBoundary {
		t.Fatalf("err=%v", err)
	}
}

func TestBuildSegmentsEmptyIndex(t *testing.T) {
	st, _ := makeStream(t)
	_, err := BuildSegments(st, index.Index{}, Options{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeSegmentEmpty {
		t.Fatalf("err=%v", err)
	}
}

func TestBuildSegmentsBadEntry(t *testing.T) {
	st, _ := makeStream(t)
	ix := index.Index{Codec: codec.H264, UnitCount: uint32(len(st.Units)),
		Entries: []index.Entry{{UnitIndex: 99, Offset: 0, Size: 1}}}
	_, err := BuildSegments(st, ix, Options{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeIndexOutOfRange {
		t.Fatalf("err=%v", err)
	}
}

func TestHashSegmentsOutOfRange(t *testing.T) {
	segs, _, data := build(t)
	segs[0].Size = int64(len(data)) * 2
	err := HashSegments(segs, data)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeSegmentOutOfRange {
		t.Fatalf("err=%v", err)
	}
}

func hashRange(b []byte) [32]byte { return sha256.Sum256(b) }

func TestAssignTimingErrors(t *testing.T) {
	segs, _, _ := build(t)
	missing := []Segment{segs[0]}
	missing[0].FirstUnit = 2 // a delta unit has no stamp in the map
	err := AssignTiming(missing, map[int]clock.Ticks{1: 0}, 10)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeSegmentOutOfRange {
		t.Fatalf("err=%v", err)
	}
	reg := []Segment{segs[0], segs[1]}
	reg[0].Timestamp = 5000
	reg[1].Timestamp = 1000
	err = AssignTiming(reg, map[int]clock.Ticks{1: 5000, 3: 1000}, 9000)
	fe, _ = fault.From(err)
	if fe == nil || fe.Code != fault.CodeTrackTimeRegression {
		t.Fatalf("err=%v", err)
	}
}
