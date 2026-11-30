package fixture

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"regress/internal"
	ing "regress/internal/rtp"
)

func TestGoodStreamReadsAndReorders(t *testing.T) {
	dir := t.TempDir()
	path, err := WriteStream(dir)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := ing.ReadAll(path)
	if err != nil {
		t.Fatalf("read good stream: %v", err)
	}
	var rtpCount, rtcpCount int
	rr, _ := ing.NewReorderer(64)
	for _, rec := range recs {
		switch rec.Type {
		case ing.RecordRTP:
			rtpCount++
			p, err := ing.PacketFromRecord(uint32(rec.Index), rec.Payload, rec.Offset)
			if err != nil {
				t.Fatalf("packet %d: %v", rec.Index, err)
			}
			rr.Push(p)
		case ing.RecordRTCP:
			rtcpCount++
			if _, err := ing.ParseRTCP(rec.Payload, rec.Offset); err != nil {
				t.Fatalf("rtcp %d: %v", rec.Index, err)
			}
		}
	}
	if rtpCount != 240 || rtcpCount != 2 {
		t.Fatalf("rtp=%d rtcp=%d", rtpCount, rtcpCount)
	}
	rr.Flush()
	for _, st := range rr.Stats() {
		if st.Gaps != 0 || st.Duplicate != 0 || st.Late != 0 {
			t.Fatalf("good stream stats %+v", st)
		}
	}
}

func TestDamagedStreamHasProblems(t *testing.T) {
	dir := t.TempDir()
	path, err := WriteDamagedStream(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The damaged stream intentionally ends with a body-short record, so
	// the reader reports a truncation after the valid records.
	recs, err := ing.ReadAll(path)
	if err == nil {
		t.Fatal("damaged stream should end in a truncated record")
	}
	if core.CodeOf(err) != core.CodeRecordTruncatedBody {
		t.Fatalf("code = %q, want %q", core.CodeOf(err), core.CodeRecordTruncatedBody)
	}
	if len(recs) == 0 {
		t.Fatal("valid records before the truncation should still be readable")
	}
	rr, _ := ing.NewReorderer(4) // small window makes drops become gaps
	var dups, reordered int
	var prevSeq uint16
	prevSet := false
	for _, rec := range recs {
		if rec.Type != ing.RecordRTP {
			continue
		}
		p, err := ing.PacketFromRecord(uint32(rec.Index), rec.Payload, rec.Offset)
		if err != nil {
			t.Fatal(err)
		}
		if p.SSRC == DefaultStream().AudioSSRC && prevSet && p.Seq < prevSeq {
			// expected around wrap only; audio does not wrap here
		}
		if prevSet && p.Seq < prevSeq {
			reordered++
		}
		prevSeq, prevSet = p.Seq, true
		if _, o := rr.Push(p); o == ing.OutcomeDuplicate {
			dups++
		}
	}
	rr.Flush()
	if dups == 0 {
		t.Fatal("expected duplicate packets")
	}
	if reordered == 0 {
		t.Fatal("expected out-of-order packets")
	}
	var gaps uint64
	for _, st := range rr.Stats() {
		gaps += st.Gaps
	}
	if gaps == 0 {
		t.Fatal("expected gaps from dropped packets")
	}
}

func TestTruncatedRecordStopsStream(t *testing.T) {
	dir := t.TempDir()
	good, err := BuildStream(DefaultStream())
	if err != nil {
		t.Fatal(err)
	}
	data := EncodeRecords(good)
	// Append a body-short record: declares 100 bytes, supplies 2.
	data = append(data, byte(ing.RecordRTP), 0, 0, 0, 100, 0x80, 0x60)
	path := filepath.Join(dir, "trunc.rec")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := ing.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for {
		_, err = r.Next()
		if err != nil {
			break
		}
	}
	if core.CodeOf(err) != core.CodeRecordTruncatedBody {
		t.Fatalf("code = %q, want %q", core.CodeOf(err), core.CodeRecordTruncatedBody)
	}
	if exit := core.ExitCode(err); exit != 2 {
		t.Fatalf("exit = %d", exit)
	}
	_ = io.EOF
}
