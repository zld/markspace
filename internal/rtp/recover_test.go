package rtp_test

import (
	"testing"

	"github.com/pion/rtp"

	"mediarc/internal/media"
	mediartp "mediarc/internal/rtp"
)

// TestUndecidableGapRetained verifies that a burst loss whose timestamp delta
// is not evenly divisible across the sequence distance cannot be recovered and
// is retained as an explicit gap, never silently fabricated.
func TestUndecidableGapRetained(t *testing.T) {
	buf := mediartp.NewReorderBuffer(5, 128)
	mk := func(seq uint16, ts uint32) *rtp.Packet {
		return &rtp.Packet{Header: rtp.Header{
			Version: 2, SequenceNumber: seq, Timestamp: ts, SSRC: 5,
		}, Payload: []byte{0xAB}}
	}
	// Sequences 0,1 then jump to 5 (missing 2,3,4) with a timestamp delta of
	// 100 across a sequence distance of 5 -> 100 % 5 == 0 would be decidable,
	// so use 103 to force a non-divisible boundary.
	for _, v := range []struct {
		s  uint16
		ts uint32
	}{{0, 0}, {1, 20}, {5, 123}, {6, 143}} {
		if _, _, err := buf.Push(mk(v.s, v.ts), int64(v.s)); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := mediartp.Finalize(buf)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, lr := range rep.Losses {
		if lr.FromExt == 2 && lr.ToExt == 5 {
			found = true
			if lr.Recovered {
				t.Fatalf("gap should be undecidable, got recovered step=%d", lr.StepTicks)
			}
			if lr.Count != 3 {
				t.Fatalf("gap count=%d want 3", lr.Count)
			}
			// No media sample may exist for the missing sequences.
			for ext := uint64(2); ext < 5; ext++ {
				for _, p := range buf.Committed() {
					if p.ExtSeq == ext {
						t.Fatalf("undecidable gap slot %d fabricated", ext)
					}
				}
			}
		}
	}
	if !found {
		t.Fatalf("expected gap [2,5), got losses=%+v", rep.Losses)
	}
	if rep.Gaps < 3 {
		t.Fatalf("gap counter=%d want >=3", rep.Gaps)
	}
}

// TestCommittedPacketsUnique locks in that recovery never duplicates an
// already-committed sequence number.
func TestCommittedPacketsUnique(t *testing.T) {
	buf := mediartp.NewReorderBuffer(11, 64)
	mk := func(seq uint16) *rtp.Packet {
		return &rtp.Packet{Header: rtp.Header{
			Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * 160, SSRC: 11,
		}, Payload: []byte{1}}
	}
	// Hole at seq 4..6, then the rest; timestamps stay evenly spaced.
	for _, s := range []uint16{0, 1, 2, 3, 7, 8, 9} {
		if _, _, err := buf.Push(mk(s), int64(s)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := mediartp.Finalize(buf); err != nil {
		t.Fatal(err)
	}
	seen := map[uint64]int{}
	for _, p := range buf.Committed() {
		seen[p.ExtSeq]++
		if seen[p.ExtSeq] > 1 {
			t.Fatalf("committed sequence %d duplicated", p.ExtSeq)
		}
	}
}

var _ = media.StageTransform
