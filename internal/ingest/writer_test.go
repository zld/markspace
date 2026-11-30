package ingest

import (
	"bytes"
	"testing"

	"mediad/internal/model"
)

func TestWriterReaderRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	o0, err := w.WriteFrame(false, []byte("rtp0"), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	bad := uint32(0x12345678)
	o1, err := w.WriteFrame(true, []byte("rtcp1"), 0, &bad)
	if err != nil {
		t.Fatal(err)
	}
	truncOff, err := w.WriteFrame(false, []byte("short"), 64, nil)
	if err != nil {
		t.Fatal(err)
	}
	if o0 != 0 || o1 <= o0 || truncOff <= o1 {
		t.Fatalf("offsets not monotonic: %d %d %d", o0, o1, truncOff)
	}

	recs, err := ReadAll(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 3 {
		t.Fatalf("want 3 records, got %d", len(recs))
	}
	if recs[0].IsRTCP || !recs[0].CRCValid || recs[0].Offset != 0 {
		t.Fatalf("record 0 wrong: %+v", recs[0])
	}
	if !recs[1].IsRTCP || recs[1].CRCValid || recs[1].Offset != o1 {
		t.Fatalf("record 1 wrong: %+v", recs[1])
	}
	if !recs[2].Truncated || recs[2].Declared != 64 || len(recs[2].Payload) != 5 {
		t.Fatalf("truncated record wrong: %+v", recs[2])
	}
}

func TestWriterRejectsOversize(t *testing.T) {
	var buf bytes.Buffer
	if _, err := NewWriter(&buf).WriteFrame(false, make([]byte, model.MaxRecordBytes+1), 0, nil); err == nil {
		t.Fatal("oversized frame must be rejected")
	}
}
