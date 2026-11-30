package media

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pion/rtp"

	"mediad/internal/errorsx"
)

func mkPackets(seq0 uint16, ts0 uint32, n int, tsStep uint32) []*rtp.Packet {
	out := make([]*rtp.Packet, n)
	for i := 0; i < n; i++ {
		out[i] = &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				PayloadType:    96,
				SequenceNumber: seq0 + uint16(i),
				Timestamp:      ts0 + uint32(i)*tsStep,
				SSRC:           42,
				Marker:         i == n-1,
			},
			Payload: []byte{byte(i), byte(i + 1), byte(i + 2), byte(i + 3)},
		}
	}
	return out
}

func writeCapture(t *testing.T, path string, rate uint32, pkts []*rtp.Packet) {
	t.Helper()
	data, err := WriteRTPCapture(rate, pkts)
	if err != nil {
		t.Fatalf("write capture: %v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRTPCaptureRoundtrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "stream.rtp")
	writeCapture(t, p, 90000, mkPackets(100, 9000, 5, 3000))
	rep, err := ReadRTPCapture(p, 3, 1<<20)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if rep.PacketCount != 5 || rep.FirstSeq != 100 || rep.LastSeq != 104 {
		t.Fatalf("sequence summary wrong: %+v", rep)
	}
	if rep.ClockRate != 90000 || rep.PayloadBytes != 20 {
		t.Fatalf("rate/payload wrong: %+v", rep)
	}
}

func TestRTPSameTimestampAllowed(t *testing.T) {
	p := filepath.Join(t.TempDir(), "same.rtp")
	pkts := mkPackets(0, 1000, 3, 0) // same timestamp = one video frame split
	writeCapture(t, p, 90000, pkts)
	if _, err := ReadRTPCapture(p, 0, 1<<20); err != nil {
		t.Fatalf("equal timestamps must be legal: %v", err)
	}
}

func TestRTPDuplicateSequence(t *testing.T) {
	p := filepath.Join(t.TempDir(), "dup.rtp")
	pkts := mkPackets(500, 0, 4, 100)
	pkts[2].SequenceNumber = 501 // duplicates packet 1's sequence
	writeCapture(t, p, 90000, pkts)
	_, err := ReadRTPCapture(p, 7, 1<<20)
	se, ok := errorsx.AsError(err)
	if !ok || se.Category != errorsx.CatRTPSequence || se.Segment != 7 {
		t.Fatalf("want rtp_sequence at segment 7, got %v", err)
	}
}

func TestRTPTimestampRegress(t *testing.T) {
	p := filepath.Join(t.TempDir(), "regress.rtp")
	pkts := mkPackets(0, 10000, 3, 100)
	pkts[2].Timestamp = 50
	writeCapture(t, p, 90000, pkts)
	_, err := ReadRTPCapture(p, 1, 1<<20)
	if !errorsx.Is(err, errorsx.CatTimeRegress) {
		t.Fatalf("want time_regression, got %v", err)
	}
}

func TestRTPCaptureTruncated(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cut.rtp")
	writeCapture(t, p, 90000, mkPackets(0, 0, 4, 100))
	good, _ := os.ReadFile(p)
	if err := os.WriteFile(p, good[:len(good)-6], 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := ReadRTPCapture(p, 2, 1<<20)
	if !errorsx.Is(err, errorsx.CatTruncatedBox) {
		t.Fatalf("want truncated_box, got %v", err)
	}
}
