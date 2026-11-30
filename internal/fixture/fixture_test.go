package fixture

import (
	"bytes"
	"testing"

	"mediasync/internal/clock"
	"mediasync/internal/mp4"
)

func TestGenerateMP4Deterministic(t *testing.T) {
	opts := MP4Options{
		Tracks:        []TrackSpec{{ID: 1, Kind: "video", Timescale: 90000, FrameDur: 3000, Frames: 20, KeyEvery: 10, SampleSize: 64}},
		Seed:          9,
		StartWithMoov: true,
	}
	a, err := GenerateMP4(opts)
	if err != nil {
		t.Fatal(err)
	}
	b, err := GenerateMP4(opts)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatalf("same seed produced different bytes")
	}
}

func TestGenerateMP4RejectsBadSpec(t *testing.T) {
	if _, err := GenerateMP4(MP4Options{}); err != ErrNoTracks {
		t.Fatalf("expected ErrNoTracks, got %v", err)
	}
	_, err := GenerateMP4(MP4Options{Tracks: []TrackSpec{{ID: 0, Kind: "video"}}})
	if err == nil {
		t.Fatalf("expected error for zero track id")
	}
}

func TestKeyframeOffset(t *testing.T) {
	spec := TrackSpec{ID: 1, Kind: "video", Timescale: 90000, FrameDur: 3000, Frames: 90, KeyEvery: 30, KeyOffset: 15, SampleSize: 32}
	spec, err := spec.validate()
	if err != nil {
		t.Fatal(err)
	}
	if spec.keyframe(0) {
		t.Fatalf("frame 0 should not be a keyframe with offset 15")
	}
	if !spec.keyframe(15) || !spec.keyframe(45) || !spec.keyframe(75) {
		t.Fatalf("offset keyframes not honoured")
	}
}

func TestGenerateMP4Scannable(t *testing.T) {
	data, err := GenerateMP4(MP4Options{
		Tracks:        []TrackSpec{{ID: 1, Kind: "video", Timescale: 90000, FrameDur: 3000, Frames: 12, KeyEvery: 6, SampleSize: 48}},
		Seed:          1,
		StartWithMoov: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	tl, err := mp4.Scan(bytes.NewReader(data), clock.Canonical, mp4.DefaultLimits())
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(tl.Tracks) != 1 || len(tl.Tracks[0].Samples) != 12 {
		t.Fatalf("timeline=%+v", tl)
	}
}

func TestGenerateRTPWrapAndReadback(t *testing.T) {
	stream, err := GenerateRTP(RTPOptions{
		Track: "audio:64k", ClockRate: 48000, PacketPeriod: 20,
		Count: 50, Seed: 5, WrapAfter: 65520, ShuffleSeed: 6,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Sequence numbers should cross the 65535 -> 0 boundary.
	var crossed bool
	for i := 1; i < len(stream.Packets); i++ {
		if stream.Packets[i-1].Seq > stream.Packets[i].Seq {
			crossed = true
		}
	}
	if !crossed {
		t.Fatalf("sequence did not wrap")
	}
	dir := t.TempDir()
	path, err := WriteRTP(dir, "s.rtp", stream)
	if err != nil {
		t.Fatal(err)
	}
	packets, err := ReadRTP(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if len(packets) != len(stream.Packets) {
		t.Fatalf("read %d packets want %d", len(packets), len(stream.Packets))
	}
}

func TestReadRTPRejectsTruncatedRecord(t *testing.T) {
	dir := t.TempDir()
	// A length prefix claiming 10 bytes but only 3 present.
	data := []byte{0, 0, 0, 10, 1, 2, 3}
	path, err := writeFile(dir, "bad.rtp", data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadRTP(path); err == nil {
		t.Fatalf("expected error for truncated record")
	}
}

func TestRTPLossRecord(t *testing.T) {
	stream, err := GenerateRTP(RTPOptions{
		Track: "audio", ClockRate: 48000, PacketPeriod: 20, Count: 100, Seed: 1,
		DropEvery: 10, DuplicateEvery: 25, ShuffleSeed: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Packets are dropped when (i+1)%10==0 (10 originals) and duplicated
	// when (i+1)%25==0 (4 originals), so the delivered copy holds
	// 100 - 10 + 4 = 94 records and 10 distinct packets are missing.
	missing := stream.MissingSeqs()
	if len(missing) != 10 {
		t.Fatalf("missing=%d", len(missing))
	}
	delivered := make(map[uint16]int)
	for _, p := range stream.DeliveredPackets() {
		delivered[p.Seq]++
	}
	if len(delivered) != 90 {
		t.Fatalf("distinct delivered=%d want 90", len(delivered))
	}
}

func TestSha256Hex(t *testing.T) {
	got := Sha256Hex([]byte("abc"))
	want := "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if got != want {
		t.Fatalf("sha256(abc)=%s", got)
	}
}
