package ts

import (
	"testing"

	"tsregress/internal/fault"
)

// builder assembles synthetic 188-byte packets for tests and fixtures.
type builder struct {
	pid int
	cc  uint8
	out []byte
}

func (b *builder) packet(payload []byte, pusi bool, af []byte) []byte {
	pkt := make([]byte, PacketSize)
	pkt[0] = SyncByte
	pkt[1] = byte(b.pid>>8) & 0x1F
	if pusi {
		pkt[1] |= 0x40
	}
	pkt[2] = byte(b.pid)
	if af != nil {
		pkt[3] = 0x30
		pkt[4] = byte(len(af))
		copy(pkt[5:], af)
		n := copy(pkt[5+len(af):], payload)
		for i := 5 + len(af) + n; i < PacketSize; i++ {
			pkt[i] = 0xFF
		}
	} else {
		pkt[3] = 0x10
		n := copy(pkt[4:], payload)
		for i := 4 + n; i < PacketSize; i++ {
			pkt[i] = 0xFF
		}
	}
	pkt[3] |= b.cc & 0x0F
	b.cc++
	b.out = append(b.out, pkt...)
	return pkt
}

func TestScanCleanStream(t *testing.T) {
	b := &builder{pid: 0x100}
	var data []byte
	for i := 0; i < 3; i++ {
		data = append(data, b.packet([]byte{byte(i)}, false, nil)...)
	}
	s := NewScanner(ScanOptions{})
	pkts := s.Feed(data)
	pkts = append(pkts, s.Close()...)
	if len(pkts) != 3 {
		t.Fatalf("packets = %d, want 3", len(pkts))
	}
	for i, p := range pkts {
		if !p.SyncOK || p.PID != 0x100 || !p.HasPayload {
			t.Fatalf("packet %d = %+v", i, p)
		}
		if p.Ordinal != uint64(i) {
			t.Fatalf("ordinal %d = %d", i, p.Ordinal)
		}
	}
	if r := s.Result(); r.SyncErrors != 0 || r.Truncated != 0 {
		t.Fatalf("result = %+v", r)
	}
}

func TestScanResyncsAfterGarbage(t *testing.T) {
	b := &builder{pid: 0x200}
	var data []byte
	data = append(data, b.packet([]byte{1}, false, nil)...)
	data = append(data, []byte{0xDE, 0xAD, 0xBE, 0xEF, 0x00, 0x11}...) // damage
	data = append(data, b.packet([]byte{2}, false, nil)...)
	data = append(data, b.packet([]byte{3}, false, nil)...)

	s := NewScanner(ScanOptions{})
	pkts := append(s.Feed(data), s.Close()...)
	if len(pkts) != 3 {
		t.Fatalf("recovered %d packets, want 3", len(pkts))
	}
	r := s.Result()
	if r.SyncErrors == 0 {
		t.Fatal("no sync error recorded")
	}
	var syncEv *fault.Event
	for _, e := range r.Events {
		if e.Code == fault.CodeTSSyncLost {
			e := e
			syncEv = &e
		}
	}
	if syncEv == nil {
		t.Fatal("no sync-lost event")
	}
	if syncEv.PIDKnown || syncEv.PacketOffset != int64(PacketSize) {
		t.Fatalf("sync event = %+v", syncEv)
	}
	if !syncEv.Span.Valid() || syncEv.Recovery != fault.RecoveredResynced {
		t.Fatalf("sync event span/recovery = %+v", syncEv)
	}
}

func TestScanTruncatedTail(t *testing.T) {
	b := &builder{pid: 0x101}
	data := b.packet([]byte{1}, false, nil)
	data = append(data, make([]byte, 100)...) // half a packet
	s := NewScanner(ScanOptions{})
	pkts := append(s.Feed(data), s.Close()...)
	if len(pkts) != 1 {
		t.Fatalf("packets = %d, want 1", len(pkts))
	}
	r := s.Result()
	if r.Truncated != 1 {
		t.Fatalf("truncated = %d, want 1", r.Truncated)
	}
	found := false
	for _, e := range r.Events {
		if e.Code == fault.CodeTSTruncated {
			found = true
			if e.Span.Empty() || e.Ordinal != 1 {
				t.Fatalf("truncated event = %+v", e)
			}
		}
	}
	if !found {
		t.Fatal("no truncated event")
	}
}

func TestScanParsesAdaptationAndPCR(t *testing.T) {
	base := uint64(90000) // 1 second at 90 kHz, extension 0
	af := make([]byte, 7)
	af[0] = 0x10 // PCR_flag
	af[1] = byte(base >> 25)
	af[2] = byte(base >> 17)
	af[3] = byte(base >> 9)
	af[4] = byte(base >> 1)
	af[5] = byte(base<<7) | 0x7E // 6 reserved bits, extension high bits zero
	af[6] = 0x00
	b := &builder{pid: 0x100}
	s := NewScanner(ScanOptions{})
	pkts := append(s.Feed(b.packet([]byte{0xAA}, false, af)), s.Close()...)
	if len(pkts) != 1 || !pkts[0].PCRKnown {
		t.Fatalf("pcr not parsed: %+v", pkts)
	}
	if pkts[0].PCR != base {
		t.Fatalf("pcr = %d, want %d", pkts[0].PCR, base)
	}
	// Adaptation field shortens the payload; the rest is 0xFF stuffing.
	if !pkts[0].HasPayload || len(pkts[0].Payload) != PacketSize-5-len(af) || pkts[0].Payload[0] != 0xAA {
		t.Fatalf("payload = %v", pkts[0].Payload)
	}
}

func TestScanChunkedFeedIsEquivalent(t *testing.T) {
	b := &builder{pid: 0x300}
	var data []byte
	for i := 0; i < 6; i++ {
		data = append(data, b.packet([]byte{byte(i)}, false, nil)...)
	}
	whole := NewScanner(ScanOptions{})
	wholePkts := append(whole.Feed(data), whole.Close()...)

	chunked := NewScanner(ScanOptions{})
	var chunkPkts []Packet
	for i := 0; i < len(data); i += 37 {
		end := i + 37
		if end > len(data) {
			end = len(data)
		}
		chunkPkts = append(chunkPkts, chunked.Feed(data[i:end])...)
	}
	chunkPkts = append(chunkPkts, chunked.Close()...)
	if len(wholePkts) != len(chunkPkts) {
		t.Fatalf("whole=%d chunked=%d", len(wholePkts), len(chunkPkts))
	}
	for i := range wholePkts {
		if wholePkts[i].Ordinal != chunkPkts[i].Ordinal || wholePkts[i].Offset != chunkPkts[i].Offset {
			t.Fatalf("packet %d differs: %+v vs %+v", i, wholePkts[i], chunkPkts[i])
		}
	}
}
