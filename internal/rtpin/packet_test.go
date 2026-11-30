package rtpin

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/pion/rtp"

	"mediakernel/internal/fault"
)

func samplePacket(seq uint16, ts uint32, payload []byte) *rtp.Packet {
	return &rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			PayloadType:    96,
			SequenceNumber: seq,
			Timestamp:      ts,
			SSRC:           0xabcdef,
			Marker:         true,
		},
		Payload: payload,
	}
}

func TestRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	tw := NewTraceWriter(&buf)
	pkts := []*rtp.Packet{
		samplePacket(0, 0, []byte("zero")),
		samplePacket(1, 160, []byte("one-one")),
		samplePacket(2, 320, []byte("two-two-two")),
	}
	offs := []uint64{0, 4, 11}
	for i, p := range pkts {
		if err := tw.Write(offs[i], uint64(i*1000), p); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReadAll(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d segments", len(got))
	}
	for i, s := range got {
		if s.Offset != offs[i] || s.Arrival != uint64(i*1000) {
			t.Fatalf("seg %d envelope fields wrong: %+v", i, s)
		}
		if s.Packet.SequenceNumber != pkts[i].SequenceNumber {
			t.Fatalf("seg %d seq mismatch", i)
		}
		if s.StreamOffset < 0 || (i > 0 && s.StreamOffset <= got[i-1].StreamOffset) {
			t.Fatalf("stream offsets must increase: %d", s.StreamOffset)
		}
	}
}

func TestEmptyStream(t *testing.T) {
	segs, err := ReadAll(bytes.NewReader(nil))
	if err != nil || len(segs) != 0 {
		t.Fatalf("empty stream must be clean EOF, got %v %v", segs, err)
	}
}

func TestTruncatedHeader(t *testing.T) {
	var buf bytes.Buffer
	tw := NewTraceWriter(&buf)
	_ = tw.Write(0, 0, samplePacket(0, 0, []byte("x")))
	raw := buf.Bytes()
	tr := NewTraceReader(bytes.NewReader(raw[:10])) // cuts inside header
	if _, err := tr.Next(); fault.AsError(err).Code != fault.CodeTruncatedPacket {
		t.Fatalf("want truncated packet, got %v", err)
	} else if fe := fault.AsError(err); fe.Offset != 0 {
		t.Fatalf("offset = %d, want 0", fe.Offset)
	}
}

func TestTruncatedBody(t *testing.T) {
	var buf bytes.Buffer
	tw := NewTraceWriter(&buf)
	_ = tw.Write(0, 0, samplePacket(0, 0, make([]byte, 100)))
	raw := buf.Bytes()
	tr := NewTraceReader(bytes.NewReader(raw[:len(raw)-5]))
	_, err := tr.Next()
	if fe := fault.AsError(err); fe == nil || fe.Code != fault.CodeTruncatedPacket || fe.Offset != 0 {
		t.Fatalf("want truncated packet at offset 0, got %v", err)
	}
}

func TestBadMagic(t *testing.T) {
	var buf bytes.Buffer
	tw := NewTraceWriter(&buf)
	_ = tw.Write(0, 0, samplePacket(0, 0, []byte("x")))
	raw := buf.Bytes()
	raw[0] = 'X'
	_, err := NewTraceReader(bytes.NewReader(raw)).Next()
	if fe := fault.AsError(err); fe == nil || fe.Code != fault.CodeBadEnvelope || fe.Offset != 0 {
		t.Fatalf("want bad envelope at 0, got %v", err)
	}
}

func TestInvalidRTP(t *testing.T) {
	// Hand-craft an envelope whose body is not a valid RTP packet.
	var buf bytes.Buffer
	body := []byte{0x00, 0x60, 0x00, 0x01} // version 0 -> invalid
	hdr := make([]byte, headerLen)
	copy(hdr[0:4], Magic[:])
	binaryPut(hdr[20:24], uint32(len(body)))
	buf.Write(hdr)
	buf.Write(body)
	_, err := NewTraceReader(&buf).Next()
	if fe := fault.AsError(err); fe == nil || fe.Code != fault.CodeInvalidRTP {
		t.Fatalf("want invalid RTP, got %v", err)
	} else if fe.Offset != int64(headerLen) {
		t.Fatalf("offset = %d, want %d", fe.Offset, headerLen)
	}
}

func TestOversizedLength(t *testing.T) {
	hdr := make([]byte, headerLen)
	copy(hdr[0:4], Magic[:])
	binaryPut(hdr[20:24], MaxPacketBytes+1)
	_, err := NewTraceReader(bytes.NewReader(hdr)).Next()
	if fe := fault.AsError(err); fe == nil || fe.Code != fault.CodeLimitExceeded {
		t.Fatalf("want limit exceeded, got %v", err)
	}
}

func TestSecondRecordAfterEOF(t *testing.T) {
	var buf bytes.Buffer
	tw := NewTraceWriter(&buf)
	_ = tw.Write(7, 1, samplePacket(9, 9, []byte("a")))
	tr := NewTraceReader(&buf)
	s, err := tr.Next()
	if err != nil || s.Offset != 7 {
		t.Fatalf("first read failed: %v", err)
	}
	if _, err := tr.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("want EOF, got %v", err)
	}
}

func binaryPut(b []byte, v uint32) {
	b[0] = byte(v >> 24)
	b[1] = byte(v >> 16)
	b[2] = byte(v >> 8)
	b[3] = byte(v)
}
