// Package rtp reorders, de-duplicates and recovers RTP capture streams. All
// classification is keyed by SSRC and an extended 64-bit sequence number; the
// adaptive wait window only changes when packets are released, never the order
// in which already-committed packets are observed.
package rtp

import (
	"github.com/pion/rtp"

	"mediarc/internal/media"
)

// Decision classifies a single packet arrival.
type Decision int

const (
	// DecisionAccepted means the packet entered the pending set or committed.
	DecisionAccepted Decision = iota
	// DecisionDuplicate means a packet with this sequence was already received.
	DecisionDuplicate
	// DecisionLate means the packet's slot was expired before it arrived; the
	// packet is counted as loss and no media sample is produced.
	DecisionLate
)

// Packet is a normalized RTP packet with an unwrapped timestamp and extended
// sequence number, pinned to its capture-file byte offset.
type Packet struct {
	SSRC       uint32
	Seq        uint16 // raw 16-bit RTP sequence number
	ExtSeq     uint64 // extended sequence number
	Timestamp  int64  // unwrapped 32-bit RTP timestamp
	SrcOffset  int64  // byte offset inside the capture input
	Marker     bool
	Payload    []byte
	ArrivalIdx int64 // order in which Push was called
}

// Metrics accumulates per-SSRC stream counters.
type Metrics struct {
	Received      int
	Duplicates    int
	Reordered     int
	Late          int
	Lost          int // window-expired missing packets plus late arrivals
	Recovered     int // losses whose seq+timestamp boundaries were decidable
	Gaps          int // undecidable losses
	WindowShrinks int
	WindowExpands int
	MaxWaitWindow int
}

// ReorderBuffer holds one SSRC's stream.
type ReorderBuffer struct {
	ssrc   uint32
	window int // current adaptive window in packets

	initialized bool
	baseExt     uint64 // extended seq of the first accepted packet
	lastMaxExt  uint64 // highest extended seq ever accepted
	nextSeq     uint64 // contiguous commit frontier

	lastTS uint32 // last raw timestamp (for unwrapping)
	tsBase int64  // unwrapped timestamp accumulator

	pending  map[uint64]*Packet // received but not yet committed
	received map[uint64]bool    // every seq accepted at least once
	expired  map[uint64]bool    // seqs given up as loss without being received
	lateSeqs map[uint64]bool

	arrival   int64
	metrics   Metrics
	committed []*Packet
}

// NewReorderBuffer creates a buffer for one SSRC with an initial window.
func NewReorderBuffer(ssrc uint32, window int) *ReorderBuffer {
	if window <= 0 {
		window = media.MaxReorderWindow
	}
	if window > media.MaxReorderWindow {
		window = media.MaxReorderWindow
	}
	return &ReorderBuffer{
		ssrc:     ssrc,
		window:   window,
		pending:  make(map[uint64]*Packet),
		received: make(map[uint64]bool),
		expired:  make(map[uint64]bool),
		lateSeqs: make(map[uint64]bool),
	}
}

// extendSeq maps a raw 16-bit sequence number onto the extended axis. It
// assumes sequence numbers arrive near the current maximum and picks the wrap
// class whose distance to the reference is at most half the 16-bit space.
func (b *ReorderBuffer) extendSeq(seq uint16) uint64 {
	if !b.initialized {
		return uint64(seq)
	}
	ref := b.lastMaxExt
	// Candidate in the same 64k epoch as ref, then its neighbours.
	base := (ref / 65536) * 65536
	cand := base + uint64(seq)
	switch {
	case dist(cand, ref) <= dist(cand+65536, ref) &&
		dist(cand, ref) <= dist(cand-65536, ref):
		return cand
	case dist(cand+65536, ref) < dist(cand-65536, ref):
		return cand + 65536
	default:
		return cand - 65536
	}
}

func dist(a, b uint64) uint64 {
	if a > b {
		return a - b
	}
	return b - a
}

// unwrapTS extends a 32-bit timestamp to a monotonic int64 axis.
func (b *ReorderBuffer) unwrapTS(ts uint32) int64 {
	if !b.initialized {
		return int64(ts)
	}
	delta := int32(ts - b.lastTS) // signed wrap-aware difference
	b.tsBase += int64(delta)
	return b.tsBase
}

// Push ingests one parsed RTP packet. It returns the normalized packet and its
// decision. Accepted packets are released through Committed in strict sequence
// order; duplicates and late packets never produce media samples.
func (b *ReorderBuffer) Push(p *rtp.Packet, srcOffset int64) (*Packet, Decision, error) {
	if p.SSRC != b.ssrc {
		return nil, 0, media.NewError(media.StageParse, media.CodeCorruptHeader,
			"SSRC does not match reorder buffer")
	}
	b.arrival++
	b.metrics.Received++

	ext := b.extendSeq(p.SequenceNumber)
	ts := b.unwrapTS(p.Timestamp)
	b.lastTS = p.Timestamp

	norm := &Packet{
		SSRC:       p.SSRC,
		Seq:        p.SequenceNumber,
		ExtSeq:     ext,
		Timestamp:  ts,
		SrcOffset:  srcOffset,
		Marker:     p.Marker,
		Payload:    append([]byte(nil), p.Payload...),
		ArrivalIdx: b.arrival,
	}

	if !b.initialized {
		b.initialized = true
		b.baseExt, b.lastMaxExt, b.nextSeq = ext, ext, ext
		b.tsBase = int64(p.Timestamp)
	}

	// A sequence already received at least once is a duplicate, even if its
	// slot has since committed; it never produces a second media sample.
	if b.received[ext] {
		b.metrics.Duplicates++
		return norm, DecisionDuplicate, nil
	}

	// Slot already expired by the adaptive window without this packet, or the
	// sequence is behind the contiguous frontier: late outside the window.
	if ext < b.nextSeq || b.expired[ext] {
		b.metrics.Late++
		b.metrics.Lost++
		b.lateSeqs[ext] = true
		return norm, DecisionLate, media.NewErrorAt(media.StageTransform,
			media.CodeLatePacket, 0, srcOffset,
			"packet arrived after its window slot was released")
	}

	// Reordering: this seq is below the highest one already accepted.
	if ext < b.lastMaxExt {
		b.metrics.Reordered++
	}
	if ext > b.lastMaxExt {
		b.lastMaxExt = ext
	}

	b.received[ext] = true
	b.pending[ext] = norm

	b.expireGaps()
	b.drain()
	return norm, DecisionAccepted, nil
}

// expireGaps advances the frontier past missing packets once the highest
// accepted sequence is at least a full window ahead, so an undelivered slot is
// declared loss rather than blocking the stream indefinitely.
func (b *ReorderBuffer) expireGaps() {
	for b.lastMaxExt >= b.nextSeq && b.lastMaxExt-b.nextSeq >= uint64(b.window) {
		if _, present := b.pending[b.nextSeq]; present {
			// Contiguous data is available; drain commits it and moves the
			// frontier, after which the window condition is re-evaluated.
			b.drain()
			continue
		}
		b.expired[b.nextSeq] = true
		b.metrics.Lost++
		b.nextSeq++
	}
}

// drain releases every contiguous packet starting at the frontier.
func (b *ReorderBuffer) drain() {
	for {
		pkt, ok := b.pending[b.nextSeq]
		if !ok {
			return
		}
		delete(b.pending, b.nextSeq)
		b.committed = append(b.committed, pkt)
		b.nextSeq++
	}
}

// SetWindow adapts the wait window. Shrinking may expire open gaps; expansion
// only delays commitment and never reorders already-committed packets.
func (b *ReorderBuffer) SetWindow(size int) error {
	if size <= 0 || size > media.MaxReorderWindow {
		return media.NewError(media.StageTransform, media.CodeLimitExceeded,
			"reorder window out of supported range")
	}
	if size < b.window {
		b.metrics.WindowShrinks++
	} else if size > b.window {
		b.metrics.WindowExpands++
	}
	if size > b.metrics.MaxWaitWindow {
		b.metrics.MaxWaitWindow = size
	}
	b.window = size
	if b.initialized {
		b.expireGaps()
		b.drain()
	}
	return nil
}

// Window returns the current adaptive window size.
func (b *ReorderBuffer) Window() int { return b.window }

// Committed returns packets released in strict extended-sequence order.
func (b *ReorderBuffer) Committed() []*Packet { return b.committed }

// Metrics returns a copy of the accumulated counters.
func (b *ReorderBuffer) Metrics() Metrics { return b.metrics }
