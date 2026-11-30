package rtpevent

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/pion/rtp"

	"mediavault/internal/clock"
)

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	ce, ok := err.(*clock.Error)
	if !ok || ce.Code != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

func writeRecord(t *testing.T, packets [][]byte) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "events.rtp")
	var rec []byte
	for _, pkt := range packets {
		var lenbuf [4]byte
		binary.BigEndian.PutUint32(lenbuf[:], uint32(len(pkt)))
		rec = append(rec, lenbuf[:]...)
		rec = append(rec, pkt...)
	}
	if err := os.WriteFile(p, rec, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDecodeAnchorAndDeltas(t *testing.T) {
	const rate = 48000
	var pkts [][]byte
	specs := []struct {
		seq uint32
		ts  uint32
		id  string
	}{
		{0, 1000, "evt-0"},
		{1, 1000 + 4800, "evt-1"},  // +0.1 s
		{2, 1000 + 24000, "evt-2"}, // +0.5 s
	}
	for _, s := range specs {
		pkt, err := EncodePacket(s.seq, rate, s.id, s.ts, 42)
		if err != nil {
			t.Fatal(err)
		}
		pkts = append(pkts, pkt)
	}
	events, err := ReadFile(writeRecord(t, pkts))
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 {
		t.Fatalf("want 3 events, got %d", len(events))
	}
	if events[0].Time.Num != 0 {
		t.Fatalf("anchor time must be zero, got %v", events[0].Time)
	}
	want := []clock.Rational{
		{Num: 0, Den: rate},
		{Num: 4800, Den: rate},
		{Num: 24000, Den: rate},
	}
	for i, ev := range events {
		if ev.Time != want[i] {
			t.Fatalf("event %d time %v, want %v", i, ev.Time, want[i])
		}
		if ev.ID != specs[i].id || ev.Seq != int(specs[i].seq) || ev.ClockRate != rate {
			t.Fatalf("event %d fields wrong: %+v", i, ev)
		}
	}
}

func TestTimestampWraparound(t *testing.T) {
	const rate = 48000
	anchor, err := EncodePacket(0, rate, "a", math.MaxUint32-100, 7)
	if err != nil {
		t.Fatal(err)
	}
	// 300 ticks later across the uint32 boundary.
	next, err := EncodePacket(1, rate, "b", (math.MaxUint32-100+300)&math.MaxUint32, 7)
	if err != nil {
		t.Fatal(err)
	}
	events, err := ReadFile(writeRecord(t, [][]byte{anchor, next}))
	if err != nil {
		t.Fatalf("wrap delta must decode: %v", err)
	}
	if events[1].Time.Num != 300 || events[1].Time.Den != rate {
		t.Fatalf("wrap delta wrong: %v", events[1].Time)
	}
}

func TestDecodeFailures(t *testing.T) {
	// Empty record.
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.rtp")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(empty); err != nil {
		wantCode(t, err, ErrEmptyRecord)
	} else {
		t.Fatalf("want ErrEmptyRecord error, got nil")
	}

	// Malformed RTP bytes behind a valid length prefix.
	bad := make([]byte, 8)
	binary.BigEndian.PutUint32(bad[:4], 4)
	bad[4] = 0x80 // claims padding/extensions but no body
	if err := os.WriteFile(filepath.Join(dir, "bad.rtp"), bad, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadFile(filepath.Join(dir, "bad.rtp")); err != nil {
		wantCode(t, err, ErrBadPacket)
	} else {
		t.Fatalf("want ErrBadPacket error, got nil")
	}

	// Valid packet, wrong payload size.
	pkt := &rtp.Packet{Header: rtp.Header{Timestamp: 1}, Payload: []byte("short")}
	raw, _ := pkt.Marshal()
	if _, err := ReadFile(writeRecord(t, [][]byte{raw})); err != nil {
		wantCode(t, err, ErrBadPayload)
	} else {
		t.Fatalf("want ErrBadPayload error, got nil")
	}

	// Clock rate mismatch against the anchor.
	a, _ := EncodePacket(0, 48000, "a", 0, 1)
	b, _ := EncodePacket(1, 44100, "b", 100, 1)
	recAB := writeRecord(t, [][]byte{a, b})
	if _, err := ReadFile(recAB); err != nil {
		wantCode(t, err, ErrClockMismatch)
	} else {
		t.Fatalf("want ErrClockMismatch error, got nil")
	}

	// Event before anchor (negative delta).
	c, _ := EncodePacket(1, 48000, "c", 0, 1)
	d, _ := EncodePacket(2, 48000, "d", ^uint32(9), 1) // -10 wrapped
	recCD := writeRecord(t, [][]byte{c, d})
	if _, err := ReadFile(recCD); err != nil {
		wantCode(t, err, ErrBadPacket)
	} else {
		t.Fatalf("want negative-delta ErrBadPacket error, got nil")
	}
}
