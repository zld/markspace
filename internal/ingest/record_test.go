package ingest

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"testing"

	"mediad/internal/model"
)

func frame(flags uint32, payload []byte, declared uint32, crcOverride *uint32) []byte {
	var b bytes.Buffer
	b.Write(frameMagic[:])
	_ = binary.Write(&b, binary.BigEndian, flags)
	_ = binary.Write(&b, binary.BigEndian, uint32(len(payload)))
	if flags&FlagTruncated != 0 {
		_ = binary.Write(&b, binary.BigEndian, declared)
	}
	b.Write(payload)
	crc := crc32.ChecksumIEEE(payload)
	if crcOverride != nil {
		crc = *crcOverride
	}
	_ = binary.Write(&b, binary.BigEndian, crc)
	return b.Bytes()
}

func TestReadRecordsWithOffsets(t *testing.T) {
	p1 := []byte("rtp-one")
	p2 := []byte("rtcp-two")
	stream := append(
		frame(0, p1, 0, nil),
		frame(FlagRTCP, p2, 0, nil)...,
	)
	recs, err := ReadAll(bytes.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("want 2 records, got %d", len(recs))
	}
	if recs[0].Offset != 0 || recs[0].IsRTCP || !recs[0].CRCValid {
		t.Fatalf("record 0 wrong: %+v", recs[0])
	}
	if recs[1].Offset != int64(len(frame(0, p1, 0, nil))) {
		t.Fatalf("record 1 offset = %d", recs[1].Offset)
	}
	if !recs[1].IsRTCP || string(recs[1].Payload) != "rtcp-two" {
		t.Fatalf("record 1 wrong: %+v", recs[1])
	}
}

func TestTruncatedAndBadCRC(t *testing.T) {
	full := []byte("this-was-the-intended-full-payload")
	short := full[:7]
	truncFrame := frame(FlagTruncated, short, uint32(len(full)), nil)
	bad := uint32(0xdeadbeef)
	badFrame := frame(0, []byte("xy"), 0, &bad)

	recs, err := ReadAll(bytes.NewReader(append(truncFrame, badFrame...)))
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("want 2 records, got %d", len(recs))
	}
	r0 := recs[0]
	if !r0.Truncated || r0.Declared != uint32(len(full)) || len(r0.Payload) != len(short) {
		t.Fatalf("truncation not represented: %+v", r0)
	}
	if !r0.CRCValid {
		t.Fatal("CRC covers available payload and should still validate")
	}
	if recs[1].CRCValid {
		t.Fatal("corrupted CRC must be flagged, not accepted")
	}
}

func TestFramingErrors(t *testing.T) {
	cases := map[string][]byte{
		"bad magic":    append([]byte("XXXX"), make([]byte, 12)...),
		"short header": frameMagic[:],
		"oversized":    append(append(frameMagic[:], be(0)...), be(model.MaxRecordBytes+1)...),
		"bad declared": frame(FlagTruncated, []byte("zz"), 1, nil), // declared < actual
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ReadAll(bytes.NewReader(raw))
			if err == nil {
				t.Fatal("want framing error")
			}
			var se *model.Error
			if !errors.As(err, &se) || se.Stage != model.StageIngest || se.Offset != 0 {
				t.Fatalf("want structured ingest error at offset 0, got %v", err)
			}
		})
	}
}

func TestEmptyStream(t *testing.T) {
	recs, err := ReadAll(bytes.NewReader(nil))
	if err != nil || len(recs) != 0 {
		t.Fatalf("empty stream: recs=%d err=%v", len(recs), err)
	}
}

func TestEOFInPayload(t *testing.T) {
	good := frame(0, []byte("abc"), 0, nil)
	_, err := ReadAll(bytes.NewReader(good[:len(good)-3]))
	if !errors.Is(err, ErrUnexpectedEOF) {
		t.Fatalf("want ErrUnexpectedEOF sentinel, got %v", err)
	}
	var se *model.Error
	if !errors.As(err, &se) || se.Stage != model.StageIngest {
		t.Fatalf("want structured ingest error, got %T %v", err, err)
	}
}

func be(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}
