package media

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pion/rtp"

	"mediasync/model"
)

func truncateFile(t *testing.T, path string, dropBytes int) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, info.Size()-int64(dropBytes)); err != nil {
		t.Fatal(err)
	}
}

func TestRTPStreamRoundTripAndTruncation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seg.rtp")
	pkts := []*rtp.Packet{
		{Header: rtp.Header{SequenceNumber: 0, Timestamp: 100, SSRC: 7, PayloadType: 96}, Payload: []byte{1}},
		{Header: rtp.Header{SequenceNumber: 1, Timestamp: 200, SSRC: 7, PayloadType: 96}, Payload: []byte{2, 3}},
	}
	if err := WriteRTPStream(path, pkts); err != nil {
		t.Fatal(err)
	}
	got, err := ReadRTPStream(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Packets) != 2 || got.Packets[1].Timestamp != 200 ||
		len(got.Packets[1].Payload) != 2 {
		t.Fatalf("round trip mismatch: %+v", got.Packets)
	}
}

func TestRTPStreamTruncatedFraming(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seg.rtp")
	pkts := []*rtp.Packet{
		{Header: rtp.Header{SequenceNumber: 0, Timestamp: 1}, Payload: []byte{9, 9, 9}},
	}
	if err := WriteRTPStream(path, pkts); err != nil {
		t.Fatal(err)
	}
	// Drop the final byte so the declared packet runs past EOF.
	truncateFile(t, path, 1)
	_, err := ReadRTPStream(path)
	me := model.AsMediaError(err)
	if me == nil || me.Category != model.CatTruncatedMedia || me.Offset < 0 {
		t.Fatalf("want TRUNCATED_MEDIA with offset, got %v", err)
	}
}
