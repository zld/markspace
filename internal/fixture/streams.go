package fixture

import (
	"github.com/pion/rtp"

	rtpx "mediapipeline/internal/rtp"
)

// genStream synthesizes one rendition's arrivals for a scenario. The shape is
// derived from the seeded PRNG so re-running the same seed is identical.
func (g *Generator) genStream(name string, ssrc uint32, sc Scenario) RTPStream {
	st := RTPStream{Name: name, ClockRate: clockRate, SSRC: ssrc}

	// Choose deterministic gap sequence numbers inside the window, avoiding
	// the first packet so a reference always exists.
	gapSet := map[uint16]bool{}
	gapCount := 3
	for len(gapSet) < gapCount {
		seq := uint16(10 + g.rng.Intn(packetsN-20))
		gapSet[seq] = true
	}

	var ordered []*rtp.Packet
	for seq := uint16(0); int(seq) < packetsN; seq++ {
		if sc != Normal && gapSet[seq] {
			st.GapSeqs = append(st.GapSeqs, seq)
			continue
		}
		ordered = append(ordered, mkPacket(ssrc, seq))
	}

	switch sc {
	case Normal:
		st.Main = withPositions(ordered)
	case Damaged:
		// Gaps stay unrecovered; additionally inject an exact duplicate
		// (must not advance time) and a conflicting duplicate (isolated).
		st.Main = withPositions(ordered)
		st.Main = append(st.Main,
			rtpx.Arrival{Pos: len(st.Main), Pkt: mkPacket(ssrc, 5)},
			rtpx.Arrival{Pos: len(st.Main) + 1,
				Pkt: rtpx.BuildPacket(ssrc, 6, 999999, 96, []byte("conflict"))},
		)
	case Recovery:
		// Reorder arrivals and provide redundancy that covers every gap.
		st.Main = withPositions(g.shuffle(ordered))
		st.Redundant = g.redundancy(ssrc, st.GapSeqs)
	}
	return st
}

// redundancy builds one RED packet carrying a copy of each gapped sequence.
func (g *Generator) redundancy(ssrc uint32, gaps []uint16) []rtpx.Arrival {
	copies := make([]rtpx.RedCopy, 0, len(gaps))
	for _, seq := range gaps {
		copies = append(copies, rtpx.RedCopy{
			Seq: seq, TS: uint32(seq) * tickStep, Payload: []byte{byte(seq)},
		})
	}
	pkt := rtpx.BuildPacket(ssrc, uint16(packetsN), 0, rtpx.PayloadTypeRed,
		rtpx.EncodeRed(copies))
	return []rtpx.Arrival{{Pos: 0, Pkt: pkt}}
}

// shuffle returns a deterministic permutation that actually moves packets out
// of order while keeping every element.
func (g *Generator) shuffle(ps []*rtp.Packet) []*rtp.Packet {
	out := append([]*rtp.Packet(nil), ps...)
	g.rng.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	// Guarantee at least one inversion so reordering logic is exercised.
	if len(out) > 2 {
		out[0], out[1] = out[1], out[0]
	}
	return out
}

func withPositions(ps []*rtp.Packet) []rtpx.Arrival {
	out := make([]rtpx.Arrival, len(ps))
	for i, p := range ps {
		out[i] = rtpx.Arrival{Pos: i, Pkt: p}
	}
	return out
}
