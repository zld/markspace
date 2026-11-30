package switchrec

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/pion/rtp"

	"continuity/internal/fault"
)

func encodePacket(t *testing.T, seq uint16, ts uint32, ssrc uint32) []byte {
	t.Helper()
	pkt := &rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			PayloadType:    96,
			SequenceNumber: seq,
			Timestamp:      ts,
			SSRC:           ssrc,
		},
		Payload: []byte{0xAA, 0xBB},
	}
	raw, err := pkt.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func frame(raw []byte) []byte {
	buf := make([]byte, 2+len(raw))
	binary.BigEndian.PutUint16(buf, uint16(len(raw)))
	copy(buf[2:], raw)
	return buf
}

func TestParseValidRecord(t *testing.T) {
	var buf bytes.Buffer
	for i, ts := range []uint32{1000, 2000, 3000} {
		buf.Write(frame(encodePacket(t, uint16(10+i), ts, 4242)))
	}
	rec, err := Parse(&buf, 90000)
	if err != nil {
		t.Fatal(err)
	}
	if rec.SSRC != 4242 || rec.FirstSeq != 10 || rec.FirstTS != 1000 {
		t.Fatalf("record header wrong: %+v", rec)
	}
	if len(rec.Packets) != 3 {
		t.Fatalf("want 3 packets, got %d", len(rec.Packets))
	}
	num, den := rec.AnchorSeconds()
	if num != 1000 || den != 90000 {
		t.Fatalf("anchor rational wrong: %d/%d", num, den)
	}
}

func TestSequenceRegressionRejected(t *testing.T) {
	var buf bytes.Buffer
	buf.Write(frame(encodePacket(t, 20, 100, 1)))
	buf.Write(frame(encodePacket(t, 20, 200, 1))) // duplicate seq, no advance
	_, err := Parse(&buf, 90000)
	if fault.CodeOf(err) != fault.CodeTimeRegress {
		t.Fatalf("want timestamp_regression, got %v", err)
	}
}

func TestSSRCChangeRejected(t *testing.T) {
	var buf bytes.Buffer
	buf.Write(frame(encodePacket(t, 1, 100, 7)))
	buf.Write(frame(encodePacket(t, 2, 200, 8)))
	_, err := Parse(&buf, 90000)
	if fault.CodeOf(err) != fault.CodeBadContainer {
		t.Fatalf("want bad_container for SSRC change, got %v", err)
	}
}

func TestTruncatedAndEmpty(t *testing.T) {
	// Half length prefix.
	half := []byte{0x00}
	if _, err := Parse(bytes.NewReader(half), 90000); fault.CodeOf(err) != fault.CodeTruncated {
		t.Fatalf("want truncated, got %v", err)
	}
	// Length declares more bytes than present.
	bad := make([]byte, 4)
	binary.BigEndian.PutUint16(bad[0:2], 100)
	bad[2] = 0x80
	bad[3] = 0x60
	if _, err := Parse(bytes.NewReader(bad), 90000); fault.CodeOf(err) != fault.CodeTruncated {
		t.Fatalf("want truncated body, got %v", err)
	}
	// Empty record.
	if _, err := Parse(bytes.NewReader(nil), 90000); fault.CodeOf(err) != fault.CodeBadContainer {
		t.Fatalf("want bad_container on empty record, got %v", err)
	}
	// Zero clock rate.
	if _, err := Parse(bytes.NewReader(nil), 0); fault.CodeOf(err) != fault.CodeArg {
		t.Fatalf("want invalid_argument, got %v", err)
	}
}

func TestMalformedRTPRejected(t *testing.T) {
	raw := []byte{0x00, 0x00} // not a valid RTP header
	buf := frame(raw)
	if _, err := Parse(bytes.NewReader(buf), 90000); fault.CodeOf(err) != fault.CodeBadContainer {
		t.Fatalf("want bad_container, got %v", err)
	}
}
