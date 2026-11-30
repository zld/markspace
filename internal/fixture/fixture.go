// Package fixture generates every input the pipeline needs from an integer
// seed: MP4/MXF container bytes and per-rendition RTP arrival streams with
// redundancy. No external files are referenced; all data is synthesized and
// deterministic for a given seed.
package fixture

import (
	"math/rand"

	"github.com/pion/rtp"

	rtpx "mediapipeline/internal/rtp"
)

// Scenario identifies one generated input family.
type Scenario string

const (
	Normal   Scenario = "normal"
	Damaged  Scenario = "damaged"
	Recovery Scenario = "recovery"
)

// RTPStream is one rendition's primary and redundancy arrivals plus the
// clock rate used to map its timestamps to the shared nanosecond clock.
type RTPStream struct {
	Name      string
	ClockRate uint32
	SSRC      uint32
	Main      []rtpx.Arrival
	Redundant []rtpx.Arrival
	// GapSeqs are the primary sequences deliberately dropped (for
	// assertions); redundancy may carry copies in the recovery scenario.
	GapSeqs []uint16
}

// Spec is the complete synthesized input set for one scenario.
type Spec struct {
	Seed      int64
	Scenario  Scenario
	MP4       []byte
	MXF       []byte
	Streams   []RTPStream
	Cutpoints int
}

// Generator turns a seed into deterministic bytes and packets.
type Generator struct{ rng *rand.Rand }

// NewGenerator seeds the deterministic PRNG.
func NewGenerator(seed int64) *Generator {
	return &Generator{rng: rand.New(rand.NewSource(seed))}
}

// streamParams fixes the shared transport shape: two renditions, 90kHz,
// packets spaced 90 ticks (1ms) apart over a 120-packet window.
const (
	clockRate = 90000
	tickStep  = 90
	packetsN  = 120
)

// mkPacket builds a primary packet for one sequence number.
func mkPacket(ssrc uint32, seq uint16) *rtp.Packet {
	return rtpx.BuildPacket(ssrc, seq, uint32(seq)*tickStep, 96,
		[]byte{byte(seq)})
}
