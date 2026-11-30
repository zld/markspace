package media

import (
	"errors"

	"github.com/pion/rtp"
)

// ErrRTPGaps means a packet sequence was missing packets or out of order.
var ErrRTPGaps = errors.New("rtp packet sequence gap")

// RTPClock maps RTP timestamps of a known clock rate onto the unified
// nanosecond time base. It tracks sequence numbers so reordered or missing
// packets are rejected instead of silently corrupting the timeline.
type RTPClock struct {
	clockRate   uint32
	lastSeq     uint16
	haveSeq     bool
	baseTS      uint32
	haveTS      bool
	packetCount int
}

// NewRTPClock requires a positive clock rate, matching the zero-timescale
// rule used by the manifest parsers.
func NewRTPClock(clockRate uint32) (*RTPClock, error) {
	if clockRate == 0 {
		return nil, ErrZeroTimescale
	}
	return &RTPClock{clockRate: clockRate}, nil
}

// Observe validates one packet's ordering and returns its duration relative
// to the first observed timestamp in integer nanoseconds.
func (c *RTPClock) Observe(pkt *rtp.Packet) (offsetNanos int64, err error) {
	if c.haveSeq {
		want := c.lastSeq + 1
		if pkt.SequenceNumber != want {
			return 0, Locate("rtp", Location{}, ErrRTPGaps,
				"unexpected sequence number")
		}
	}
	if !c.haveTS {
		c.baseTS = pkt.Timestamp
		c.haveTS = true
	}
	c.lastSeq = pkt.SequenceNumber
	c.haveSeq = true
	c.packetCount++

	// Unsigned subtraction gives the correct wrap-around delta for uint32.
	delta := pkt.Timestamp - c.baseTS
	return ScaleToNanos(int64(delta), c.clockRate)
}

// Packets returns how many in-order packets have been observed.
func (c *RTPClock) Packets() int { return c.packetCount }
