package ing

import (
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/pion/rtp"

	"regress/internal"
)

// encodeRecords frames records exactly as the reader expects: type, 4-byte
// big-endian length, payload.
func encodeRecords(recs ...Record) []byte {
	var out []byte
	for _, r := range recs {
		out = append(out, byte(r.Type))
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(r.Payload)))
		out = append(out, l[:]...)
		out = append(out, r.Payload...)
	}
	return out
}

func writeFile(t *testing.T, data []byte) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "in.rec")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func buildRTP(seq uint16, ts uint32, ssrc uint32, payload []byte) []byte {
	p := &rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			SequenceNumber: seq,
			Timestamp:      ts,
			SSRC:           ssrc,
			PayloadType:    96,
		},
		Payload: payload,
	}
	b, err := p.Marshal()
	if err != nil {
		panic(err)
	}
	return b
}

func TestReaderFramesRealRTPPackets(t *testing.T) {
	data := encodeRecords(
		Record{Type: RecordRTP, Payload: buildRTP(7, 9000, 42, []byte("first"))},
		Record{Type: RecordRTP, Payload: buildRTP(8, 12000, 42, []byte("second"))},
	)
	r, err := Open(writeFile(t, data))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	want := []struct {
		seq uint16
		ts  uint32
	}{{7, 9000}, {8, 12000}}
	for i, w := range want {
		rec, err := r.Next()
		if err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
		pk, err := PacketFromRecord(uint32(rec.Index), rec.Payload, rec.Offset)
		if err != nil {
			t.Fatalf("parse %d: %v", i, err)
		}
		if pk.Seq != w.seq || pk.RTPTS != w.ts || pk.SSRC != 42 {
			t.Fatalf("packet %d = %+v", i, pk)
		}
	}
}

func TestReaderReadsInInputOrder(t *testing.T) {
	data := encodeRecords(
		Record{Type: RecordRTP, Payload: []byte{1, 2, 3}},
		Record{Type: RecordRTCP, Payload: []byte{4, 5}},
		Record{Type: RecordRTP, Payload: []byte{6}},
	)
	r, err := Open(writeFile(t, data))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	wantTypes := []RecordType{RecordRTP, RecordRTCP, RecordRTP}
	wantOffsets := []int64{0, 8, 15}
	for i := 0; i < 3; i++ {
		rec, err := r.Next()
		if err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
		if rec.Index != i || rec.Type != wantTypes[i] || rec.Offset != wantOffsets[i] {
			t.Fatalf("record %d = idx %d type %v offset %d", i, rec.Index, rec.Type, rec.Offset)
		}
	}
	if _, err := r.Next(); err == nil {
		t.Fatal("expected EOF")
	}
}

func TestReaderTruncatedHeaderReportsOffset(t *testing.T) {
	data := []byte{byte(RecordRTP), 0, 0, 0}
	r, err := Open(writeFile(t, data))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	_, err = r.Next()
	if core.CodeOf(err) != core.CodeRecordTruncatedHeader {
		t.Fatalf("code = %q, want %q", core.CodeOf(err), core.CodeRecordTruncatedHeader)
	}
	if core.OffsetOf(err) != 0 {
		t.Fatalf("offset = %d, want 0", core.OffsetOf(err))
	}
	if exit := core.ExitCode(err); exit != 2 {
		t.Fatalf("exit = %d, want 2", exit)
	}
}

func TestReaderTruncatedBodyStopsStream(t *testing.T) {
	data := encodeRecords(Record{Type: RecordRTP, Payload: []byte{1}})
	// Declare 10 bytes but supply 2.
	data = append(data, byte(RecordRTP), 0, 0, 0, 10, 7, 8)
	r, err := Open(writeFile(t, data))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := r.Next(); err != nil {
		t.Fatalf("first record: %v", err)
	}
	_, err = r.Next()
	if core.CodeOf(err) != core.CodeRecordTruncatedBody {
		t.Fatalf("code = %q, want %q", core.CodeOf(err), core.CodeRecordTruncatedBody)
	}
	if core.OffsetOf(err) != 6 {
		t.Fatalf("offset = %d, want 6", core.OffsetOf(err))
	}
	// The stream is exhausted after the error; no later record appears.
	if _, again := r.Next(); core.CodeOf(again) != core.CodeRecordTruncatedBody {
		t.Fatalf("sticky error = %v", again)
	}
}

func TestReaderRejectsOversizeAndBadType(t *testing.T) {
	big := encodeRecords(Record{Type: RecordRTP})
	binary.BigEndian.PutUint32(big[1:], MaxPayload+1)
	r, _ := Open(writeFile(t, big))
	_, err := r.Next()
	r.Close()
	if core.CodeOf(err) != core.CodeRecordLengthInvalid {
		t.Fatalf("oversize code = %q", core.CodeOf(err))
	}

	bad := encodeRecords(Record{Type: RecordType(0x09), Payload: []byte{1}})
	r, _ = Open(writeFile(t, bad))
	_, err = r.Next()
	r.Close()
	if core.CodeOf(err) != core.CodeRecordTypeInvalid {
		t.Fatalf("bad type code = %q", core.CodeOf(err))
	}
}

func TestReaderEmptyFileIsCleanEOF(t *testing.T) {
	r, _ := Open(writeFile(t, nil))
	defer r.Close()
	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("empty file: %v, want io.EOF", err)
	}
}
