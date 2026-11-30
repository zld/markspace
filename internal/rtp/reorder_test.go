package rtp_test

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/pion/rtp"

	"mediarc/internal/fixture"
	"mediarc/internal/media"
	mediartp "mediarc/internal/rtp"
)

func writeCapture(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cap.rtpc")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReorderDedupAndCommittedOrder(t *testing.T) {
	spec := fixture.RTPSpec{
		SSRC: 4242, PayloadType: 96, ClockRate: 90000, PacketCount: 20,
		TStep: 160, PayloadLen: 12, Disorder: 4, Duplicates: 3,
	}
	res, err := fixture.BuildRTPCapture(spec, 17)
	if err != nil {
		t.Fatal(err)
	}
	buf := mediartp.NewReorderBuffer(4242, 32)
	path := writeCapture(t, res.Data)
	cr, err := mediartp.OpenCapture(path)
	if err != nil {
		t.Fatal(err)
	}
	defer cr.Close()

	var decisions []mediartp.Decision
	for {
		pkt, off, rerr := cr.ReadPacket()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			t.Fatalf("read: %v", rerr)
		}
		_, dec, perr := buf.Push(pkt, off)
		if perr != nil && dec != mediartp.DecisionLate {
			t.Fatalf("push: %v", perr)
		}
		decisions = append(decisions, dec)
	}

	m := buf.Metrics()
	if m.Received != len(res.SentSequences) {
		t.Fatalf("received=%d want %d", m.Received, len(res.SentSequences))
	}
	if m.Duplicates != 3 {
		t.Fatalf("duplicates=%d want 3", m.Duplicates)
	}
	if m.Reordered == 0 {
		t.Fatal("expected reordered packets")
	}
	// Committed packets must be strictly increasing in extended sequence.
	committed := buf.Committed()
	for i := 1; i < len(committed); i++ {
		if committed[i].ExtSeq <= committed[i-1].ExtSeq {
			t.Fatalf("committed order violated at %d", i)
		}
	}
	// Committed set must contain no duplicate sequence numbers.
	seen := map[uint64]bool{}
	for _, p := range committed {
		if seen[p.ExtSeq] {
			t.Fatalf("duplicate committed seq %d", p.ExtSeq)
		}
		seen[p.ExtSeq] = true
	}
}

func TestBurstLossRecoveryNoFabrication(t *testing.T) {
	spec := fixture.RTPSpec{
		SSRC: 7, PayloadType: 97, ClockRate: 90000, PacketCount: 30,
		TStep: 160, PayloadLen: 10, BurstLoss: 5, BurstAt: 10,
	}
	res, err := fixture.BuildRTPCapture(spec, 17)
	if err != nil {
		t.Fatal(err)
	}
	buf := mediartp.NewReorderBuffer(7, 64)
	cr, err := mediartp.OpenCapture(writeCapture(t, res.Data))
	if err != nil {
		t.Fatal(err)
	}
	defer cr.Close()
	for {
		pkt, off, rerr := cr.ReadPacket()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			t.Fatal(rerr)
		}
		if _, _, perr := buf.Push(pkt, off); perr != nil {
			t.Fatalf("push: %v", perr)
		}
	}
	rep, err := mediartp.Finalize(buf)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Losses) == 0 {
		t.Fatal("expected at least one loss range")
	}
	var recoveredTotal int
	for _, lr := range rep.Losses {
		if lr.Recovered {
			recoveredTotal += lr.Count
			if lr.StepTicks != 160 {
				t.Fatalf("recovered step=%d want 160", lr.StepTicks)
			}
			for ext := lr.FromExt; ext < lr.ToExt; ext++ {
				for _, p := range buf.Committed() {
					if p.ExtSeq == ext {
						t.Fatalf("recovered slot %d must not be fabricated", ext)
					}
				}
			}
		}
	}
	if recoveredTotal != 5 {
		t.Fatalf("recovered=%d want 5", recoveredTotal)
	}
}

func TestTimestampWrapAndSeqWrap(t *testing.T) {
	buf := mediartp.NewReorderBuffer(1, 16)
	mk := func(seq uint16, ts uint32) *rtp.Packet {
		return &rtp.Packet{Header: rtp.Header{
			Version: 2, SequenceNumber: seq, Timestamp: ts, SSRC: 1,
		}, Payload: []byte{1, 2, 3}}
	}
	// Sequence wrap: 65534, 65535, 0, 1 in arrival order.
	for _, v := range []struct {
		s  uint16
		ts uint32
	}{
		{65534, 1000}, {65535, 1160}, {0, 1320}, {1, 1480},
	} {
		if _, d, err := buf.Push(mk(v.s, v.ts), 0); err != nil || d != mediartp.DecisionAccepted {
			t.Fatalf("wrap push failed: %v decision=%d", err, d)
		}
	}
	committed := buf.Committed()
	if len(committed) != 4 {
		t.Fatalf("committed=%d want 4", len(committed))
	}
	if committed[3].ExtSeq != 65537 {
		t.Fatalf("extended seq not unwrapped: %d", committed[3].ExtSeq)
	}
	if committed[3].Timestamp != 1480 {
		t.Fatalf("timestamp not monotonic: %d", committed[3].Timestamp)
	}
	// Re-pushing seq 0 is a duplicate, not a second wrap epoch.
	_, d, _ := buf.Push(mk(0, 1320), 0)
	if d != mediartp.DecisionDuplicate {
		t.Fatalf("expected duplicate got %d", d)
	}
}

func TestLatePacketOutsideWindowCountedAsLoss(t *testing.T) {
	// Window 2: a jump of >=2 beyond the frontier expires intervening slots.
	buf := mediartp.NewReorderBuffer(9, 2)
	mk := func(seq uint16) *rtp.Packet {
		return &rtp.Packet{Header: rtp.Header{
			Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * 100, SSRC: 9,
		}}
	}
	// Commit seq 0, then jump to seq 3: slots 1 and 2 fall outside the window
	// and are expired as loss. A later arrival of expired seq 1 is "late".
	for _, s := range []uint16{0, 3} {
		if _, _, err := buf.Push(mk(s), int64(s)); err != nil {
			t.Fatal(err)
		}
	}
	_, dec, err := buf.Push(mk(1), 999)
	if dec != mediartp.DecisionLate || media.AsError(err) == nil {
		t.Fatalf("expected late rejection, got dec=%d err=%v", dec, err)
	}
	if buf.Metrics().Late != 1 || buf.Metrics().Lost < 1 {
		t.Fatalf("late/lost counters wrong: %+v", buf.Metrics())
	}
	// A re-arrival of a still-in-window received packet is a duplicate.
	if _, d, _ := buf.Push(mk(3), 1000); d != mediartp.DecisionDuplicate {
		t.Fatalf("expected duplicate for live seq, got %d", d)
	}
}

func TestAdaptiveWindowStateChanges(t *testing.T) {
	buf := mediartp.NewReorderBuffer(3, 32)
	if err := buf.SetWindow(16); err != nil {
		t.Fatal(err)
	}
	if err := buf.SetWindow(48); err != nil {
		t.Fatal(err)
	}
	m := buf.Metrics()
	if m.WindowShrinks != 1 || m.WindowExpands != 1 || m.MaxWaitWindow != 48 {
		t.Fatalf("window metrics wrong: %+v", m)
	}
	if err := buf.SetWindow(media.MaxReorderWindow + 1); err == nil {
		t.Fatal("expected limit error for oversized window")
	}
}

func TestCaptureRejectsBadMagicAndTruncation(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.rtpc")
	if err := os.WriteFile(bad, []byte("NOTMAGIC"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mediartp.OpenCapture(bad); media.AsError(err) == nil {
		t.Fatal("expected corrupt header on bad magic")
	}
	trunc := filepath.Join(dir, "trunc.rtpc")
	valid, _ := fixture.BuildRTPCapture(fixture.RTPSpec{
		SSRC: 1, PacketCount: 2, TStep: 10, PayloadLen: 4,
	}, 1)
	if err := os.WriteFile(trunc, valid.Data[:len(mediartp.CaptureMagic)+5], 0o600); err != nil {
		t.Fatal(err)
	}
	cr, err := mediartp.OpenCapture(trunc)
	if err != nil {
		t.Fatal(err)
	}
	defer cr.Close()
	if _, _, rerr := cr.ReadPacket(); media.AsError(rerr) == nil {
		t.Fatal("expected truncation error")
	}
}
