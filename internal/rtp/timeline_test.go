package rtp

import (
	"testing"

	pionrtp "github.com/pion/rtp"

	"archivectl/internal/clock"
)

func makeBlob(t *testing.T, seq uint16, ts uint32, payload []byte) []byte {
	t.Helper()
	p := &pionrtp.Packet{
		Header: pionrtp.Header{
			Version:        2,
			PayloadType:    96,
			SequenceNumber: seq,
			Timestamp:      ts,
			SSRC:           0x11223344,
			Marker:         seq%25 == 0,
		},
		Payload: payload,
	}
	b, err := p.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseCleanStream(t *testing.T) {
	var blobs [][]byte
	for i := 0; i < 30; i++ {
		blobs = append(blobs, makeBlob(t, uint16(100+i), uint32(i*3000), []byte{1, 2, 3}))
	}
	tl, err := Parse(blobs, Options{ClockRate: 90000})
	if err != nil {
		t.Fatal(err)
	}
	if !tl.Clean || len(tl.Issues) != 0 {
		t.Fatalf("unexpected issues: %v", tl.Summary())
	}
	if tl.PacketCount != 30 || tl.PayloadByte != 90 {
		t.Fatalf("count=%d bytes=%d", tl.PacketCount, tl.PayloadByte)
	}
	// 29 frame intervals of 3000 ticks at 90 kHz = 29*1/30 s.
	want := int64(29) * clock.Second / 30
	if tl.DurationNs != want {
		t.Fatalf("duration=%d want %d", tl.DurationNs, want)
	}
}

func TestSequenceGapAndReordering(t *testing.T) {
	var blobs [][]byte
	for _, seq := range []uint16{1, 2, 3, 6, 4, 5, 7} {
		blobs = append(blobs, makeBlob(t, seq, uint32(seq)*3000, []byte{9}))
	}
	tl, err := Parse(blobs, Options{ClockRate: 90000})
	if err != nil {
		t.Fatal(err)
	}
	if tl.Clean {
		t.Fatal("expected issues")
	}
	if tl.Lost != 2 {
		t.Fatalf("lost=%d", tl.Lost)
	}
	if tl.Reordered != 2 {
		t.Fatalf("reordered=%d", tl.Reordered)
	}
	codes := map[string]int{}
	for _, is := range tl.Issues {
		codes[is.Code]++
	}
	if codes[clock.CodeRTPSec] != 3 {
		t.Fatalf("sequence issues=%d want 3 (%v)", codes[clock.CodeRTPSec], tl.Summary())
	}
}

func TestTimestampWrap(t *testing.T) {
	start := uint32(0xFFFFF000)
	var blobs [][]byte
	for i := 0; i < 20; i++ {
		ts := start + uint32(i*3000)
		blobs = append(blobs, makeBlob(t, uint16(i), ts, []byte{0}))
	}
	tl, err := Parse(blobs, Options{ClockRate: 90000})
	if err != nil {
		t.Fatal(err)
	}
	if !tl.Clean {
		t.Fatalf("wrap should not produce issues: %v", tl.Summary())
	}
	want := int64(19) * clock.Second / 30
	if tl.DurationNs != want {
		t.Fatalf("wrap duration=%d want %d", tl.DurationNs, want)
	}
}

func TestSequenceWrap(t *testing.T) {
	var blobs [][]byte
	for i := 0; i < 10; i++ {
		seq := uint16(65530 + i)
		blobs = append(blobs, makeBlob(t, seq, uint32(i*3000), []byte{0}))
	}
	tl, err := Parse(blobs, Options{ClockRate: 90000})
	if err != nil {
		t.Fatal(err)
	}
	if !tl.Clean {
		t.Fatalf("sequence wrap should be clean: %v", tl.Summary())
	}
}

func TestUndecodablePacket(t *testing.T) {
	tl, err := Parse([][]byte{{0x80}}, Options{ClockRate: 90000})
	if err != nil {
		t.Fatal(err)
	}
	if tl.Clean || len(tl.Issues) != 1 || tl.Issues[0].Code != clock.CodeRTPTimestamp {
		t.Fatalf("issues=%v", tl.Summary())
	}
	if tl.PacketCount != 0 {
		t.Fatalf("packet count=%d", tl.PacketCount)
	}
}

func TestClockRateRequired(t *testing.T) {
	if _, err := Parse(nil, Options{}); clock.CodeOf(err) != clock.CodeRTPTimestamp {
		t.Fatalf("code=%s", clock.CodeOf(err))
	}
}

func TestToNanosRelative(t *testing.T) {
	base := uint32(1000000)
	var blobs [][]byte
	for i := 0; i < 5; i++ {
		blobs = append(blobs, makeBlob(t, uint16(i), base+uint32(i*4500), []byte{0}))
	}
	tl, _ := Parse(blobs, Options{ClockRate: 90000})
	if got := tl.ToNanos(base + 4500); got != clock.Second/20 {
		t.Fatalf("relative=%d want %d", got, clock.Second/20)
	}
}
