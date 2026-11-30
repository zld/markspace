package rtptrace

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/pion/rtp"
)

// rec builds one trace record carrying a single-fragment frame.
func rec(t *testing.T, seq uint16, frameIdx uint32) Record {
	t.Helper()
	payload := EncodePayload(PayloadHeader{FrameIndex: frameIdx, FragIndex: 0, FragCount: 1},
		[]byte{byte(frameIdx)})
	pkt := &rtp.Packet{
		Header:  rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(frameIdx) * 3000, SSRC: 7},
		Payload: payload,
	}
	return Record{Offset: int64(seq) * 100, Packet: pkt}
}

func process(t *testing.T, recs []Record) Result {
	t.Helper()
	out, err := Process("test", recs, 8)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestInOrder(t *testing.T) {
	out := process(t, []Record{rec(t, 1, 0), rec(t, 2, 1), rec(t, 3, 2)})
	if out.Stats.Packets != 3 || out.Stats.Duplicates != 0 || out.Stats.Reordered != 0 || out.Stats.Lost != 0 {
		t.Fatalf("bad stats: %+v", out.Stats)
	}
	if len(out.Frames) != 3 {
		t.Fatalf("frames = %d", len(out.Frames))
	}
}

func TestDuplicateCountedOnce(t *testing.T) {
	r := rec(t, 5, 0)
	out := process(t, []Record{r, r, rec(t, 6, 1)})
	if out.Stats.Duplicates != 1 || out.Stats.Packets != 3 || len(out.Frames) != 2 {
		t.Fatalf("dup handling wrong: %+v frames=%d", out.Stats, len(out.Frames))
	}
}

func TestInWindowReorder(t *testing.T) {
	out := process(t, []Record{rec(t, 1, 0), rec(t, 3, 2), rec(t, 2, 1)})
	if out.Stats.Reordered != 1 || out.Stats.Lost != 0 {
		t.Fatalf("reorder stats wrong: %+v", out.Stats)
	}
	// Frames come out in frame-index order after reassembly.
	for i, f := range out.Frames {
		if f.Index != uint32(i) {
			t.Fatalf("frame %d out of order: %+v", i, out.Frames)
		}
	}
}

func TestWrapNotReordered(t *testing.T) {
	out := process(t, []Record{
		rec(t, 65534, 0), rec(t, 65535, 1), rec(t, 0, 2), rec(t, 1, 3),
	})
	if out.Stats.Reordered != 0 || out.Stats.Lost != 0 || out.Stats.Duplicates != 0 {
		t.Fatalf("wrap must not count as reorder: %+v", out.Stats)
	}
	if len(out.Frames) != 4 {
		t.Fatalf("frames = %d", len(out.Frames))
	}
}

func TestBurstLossCounted(t *testing.T) {
	var recs []Record
	for seq := uint16(10); seq < 20; seq++ {
		if seq >= 13 && seq <= 16 { // burst of 4 lost
			continue
		}
		recs = append(recs, rec(t, seq, uint32(seq)))
	}
	out := process(t, recs)
	if out.Stats.Lost != 4 {
		t.Fatalf("lost = %d, want 4", out.Stats.Lost)
	}
}

func TestMissingFragmentNeverFabricated(t *testing.T) {
	// Frame 9 needs 2 fragments; only the first arrives.
	p1 := EncodePayload(PayloadHeader{FrameIndex: 9, FragIndex: 0, FragCount: 2}, []byte{1})
	pkt := &rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: 1, SSRC: 7}, Payload: p1}
	out := process(t, []Record{{Offset: 0, Packet: pkt}})
	if len(out.Frames) != 0 {
		t.Fatalf("incomplete frame must not be emitted: %+v", out.Frames)
	}
	if out.Stats.Lost != 1 {
		t.Fatalf("incomplete frame must count as lost: %+v", out.Stats)
	}
}

func TestReadTraceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rtp.bin")
	payload := EncodePayload(PayloadHeader{FrameIndex: 1, FragIndex: 0, FragCount: 1}, []byte{9})
	pkt := &rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: 42, SSRC: 7}, Payload: payload}
	raw, err := pkt.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2+len(raw))
	binary.BigEndian.PutUint16(buf, uint16(len(raw)))
	copy(buf[2:], raw)
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	recs, err := ReadTrace(path)
	if err != nil || len(recs) != 1 || recs[0].Packet.SequenceNumber != 42 {
		t.Fatalf("round trip failed: %v %+v", err, recs)
	}
	// Truncated record must be located.
	if err := os.WriteFile(path, buf[:len(buf)-3], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadTrace(path); err == nil {
		t.Fatal("truncated trace must fail")
	}
}
