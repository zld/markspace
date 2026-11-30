package archive

import "testing"

func parseRTPBytes(t *testing.T, data []byte) []RTPPacket {
	t.Helper()
	r := ParseRTPFile(data, "rtp", 90000)
	if len(r.Anomalies) != 0 {
		t.Fatalf("unexpected RTP parse anomalies: %v", r.Anomalies)
	}
	return r.Ordered
}

func TestReorderDuplicateAndOrder(t *testing.T) {
	f := BuildRTP(7, 24, true)
	pkts := parseRTPBytes(t, f.Data)
	ordered, anoms, stats := ReorderStream(pkts, ReorderOptions{WaitWindow: 8})
	if stats.Duplicates != 1 {
		t.Fatalf("duplicates=%d", stats.Duplicates)
	}
	if stats.Reordered != 1 {
		t.Fatalf("reordered=%d", stats.Reordered)
	}
	if stats.Missing != 3 || stats.Bursts != 1 {
		t.Fatalf("missing=%d bursts=%d", stats.Missing, stats.Bursts)
	}
	if len(ordered) != stats.Received-stats.Duplicates {
		t.Fatalf("ordered=%d received=%d duplicates=%d", len(ordered), stats.Received, stats.Duplicates)
	}
	if len(anoms) != 1 || anoms[0].Code != CodeRTPMissingBurst {
		t.Fatalf("anomalies=%v", anoms)
	}
	for i := 1; i < len(ordered); i++ {
		if ordered[i].Seq == ordered[i-1].Seq {
			t.Fatalf("duplicate sequence survived at %d", i)
		}
	}
}

func TestReorderWrapAround(t *testing.T) {
	// Six packets straddling 65535 -> 0.
	var data []byte
	seqs := []uint16{65533, 65534, 65535, 0, 1, 2}
	for i, s := range seqs {
		p := rtpPacket{ssrc: 1, seq: s, ts: uint32(90000 + i*3000), payload: []byte{byte(i)}}
		data = append(data, encodeRTPRecord(p.marshal())...)
	}
	pkts := parseRTPBytes(t, data)
	ordered, anoms, stats := ReorderStream(pkts, ReorderOptions{WaitWindow: 8})
	if len(anoms) != 0 || stats.Missing != 0 {
		t.Fatalf("wrap misread: %v stats=%+v", anoms, stats)
	}
	if len(ordered) != len(seqs) {
		t.Fatalf("ordered=%d", len(ordered))
	}
	for i, p := range ordered {
		if p.Seq != seqs[i] {
			t.Fatalf("position %d: seq=%d want %d", i, p.Seq, seqs[i])
		}
	}
}

func TestReorderWaitWindowSuppressesShortTail(t *testing.T) {
	// A hole with too few followers stays undecided; with a tiny wait window
	// and enough followers it is declared.
	var data []byte
	for _, s := range []uint16{1, 2, 4, 5, 6} {
		data = append(data, encodeRTPRecord(rtpPacket{ssrc: 1, seq: s, ts: uint32(s) * 3000, payload: []byte{1}}.marshal())...)
	}
	pkts := parseRTPBytes(t, data)
	_, anoms, stats := ReorderStream(pkts, ReorderOptions{WaitWindow: 8})
	if stats.Missing != 0 || len(anoms) != 0 {
		t.Fatalf("short tail declared missing: %v %+v", anoms, stats)
	}
	// With a tiny wait window it is declared.
	_, anoms, stats = ReorderStream(pkts, ReorderOptions{WaitWindow: 1})
	if stats.Missing != 1 || len(anoms) != 1 {
		t.Fatalf("wait window 1: %v %+v", anoms, stats)
	}
	if anoms[0].Interval.End <= anoms[0].Interval.Start {
		t.Fatalf("burst interval must be non-empty: %v", anoms[0].Interval)
	}
}

func TestRTPMalformedRecord(t *testing.T) {
	var data []byte
	data = append(data, encodeRTPRecord(rtpPacket{ssrc: 1, seq: 1, ts: 0, payload: []byte{1}}.marshal())...)
	// A record claiming more bytes than remain.
	data = append(data, 0x00, 0x00, 0x10, 0x00, 1, 2, 3)
	r := ParseRTPFile(data, "rtp", 90000)
	if len(r.Anomalies) == 0 || r.Anomalies[0].Code != CodeRTPMalformed {
		t.Fatalf("malformed record not reported: %v", r.Anomalies)
	}
	if r.Anomalies[0].Offset <= 0 {
		t.Fatalf("malformed record offset not set: %d", r.Anomalies[0].Offset)
	}
	if len(r.Ordered) != 1 {
		t.Fatalf("valid prefix lost: %d", len(r.Ordered))
	}
}

func encodeRTPRecord(p []byte) []byte {
	out := make([]byte, 4, 4+len(p))
	out[0] = byte(len(p) >> 24)
	out[1] = byte(len(p) >> 16)
	out[2] = byte(len(p) >> 8)
	out[3] = byte(len(p))
	return append(out, p...)
}
