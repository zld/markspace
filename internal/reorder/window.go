// Package reorder removes arrival-order disorder within one epoch of one
// track/source. Sequence numbers are expanded to a monotonic int64 space so
// 16-bit wraparound stays continuous. Missing sequence numbers are reported
// as gaps when the reorder window closes; the kernel never fabricates the
// missing packets, and a repeated sequence number is counted exactly once.
package reorder

import (
	"github.com/pion/rtp"

	"mediad/internal/model"
)

// EventKind classifies window output.
type EventKind int

const (
	// EventPacket is one packet released in sequence order.
	EventPacket EventKind = iota
	// EventGap marks one contiguous run of sequence numbers that never
	// arrived before the window moved past them.
	EventGap
	// EventDuplicate marks a packet whose sequence number was already
	// accepted; it carries no data into the output stream.
	EventDuplicate
)

// Packet is an RTP packet bound to its raw input position.
type Packet struct {
	RTP         *rtp.Packet
	Raw         []byte
	Offset      int64
	SSRC        uint32
	ExpandedSeq int64
}

// Event is one ordered output item of the window.
type Event struct {
	Kind       EventKind
	Packet     *Packet
	GapStart   int64 // expanded sequence space; original value is uint16(GapStart)
	GapEnd     int64
	Offset     int64 // raw input offset anchoring the event
	PrevOffset int64 // offset of the packet immediately before the event
}

// DefaultMaxReorder bounds how far a late packet may lag the highest seen
// sequence before the intervening positions are closed as gaps.
const DefaultMaxReorder = 64

// Window reorders a single monotonic sequence space. A source switch or
// epoch boundary gets a fresh Window.
type Window struct {
	maxReorder int64

	init       bool
	nextExp    int64 // lowest expanded sequence not yet released
	highestExp int64 // highest expanded sequence accepted
	last16     uint16

	buf  map[int64]*Packet // accepted but not yet released
	seen map[int64]struct{}

	lastOffset int64 // offset of the most recently released packet
}

// NewWindow builds a window with the given reorder depth; 0 selects the
// default.
func NewWindow(maxReorder uint16) *Window {
	m := int64(maxReorder)
	if m == 0 {
		m = DefaultMaxReorder
	}
	return &Window{
		maxReorder: m,
		buf:        make(map[int64]*Packet),
		seen:       make(map[int64]struct{}),
		lastOffset: -1,
	}
}

// expand maps a raw 16-bit sequence number onto the monotonic space,
// interpreting the difference from the previous packet as a signed 16-bit
// delta. Valid while both packets belong to the same epoch.
func (w *Window) expand(seq uint16) int64 {
	if !w.init {
		return 0
	}
	delta := int16(seq - w.last16)
	return w.highestExp + int64(delta)
}

// Insert accepts one packet. It returns the events the insertion released
// (window closures, in order) and dup=true when the packet is a repeat of an
// already accepted sequence number. Duplicates never enter the output.
func (w *Window) Insert(p *Packet) (events []Event, dup bool, err error) {
	if p == nil || p.RTP == nil {
		return nil, false, model.NewError(model.StageReorder, "nil packet inserted", nil)
	}
	seq := p.RTP.SequenceNumber

	if !w.init {
		w.init = true
		w.nextExp, w.highestExp = 0, 0
		w.last16 = seq
		p.ExpandedSeq = 0
		w.buf[0] = p
		w.seen[0] = struct{}{}
		events = w.closeMature(p.Offset)
		return events, false, nil
	}

	exp := w.expand(seq)
	if _, ok := w.seen[exp]; ok {
		return events, true, nil
	}
	// A position older than the reorder depth can never be accepted: the
	// window has already closed (or will never reach) it. Such late packets
	// are duplicates from the stream's point of view and carry no data.
	if w.highestExp-exp > w.maxReorder {
		return events, true, nil
	}
	// A lower position may only appear while nothing below it has been
	// released; once a gap closes, nextExp only moves up and any older
	// arrival is rejected by the depth check above.
	if exp < w.nextExp {
		w.nextExp = exp
	}

	p.ExpandedSeq = exp
	w.buf[exp] = p
	w.seen[exp] = struct{}{}
	if exp > w.highestExp {
		w.highestExp = exp
		w.last16 = seq
	}
	events = w.closeMature(p.Offset)
	return events, false, nil
}

// closeMature releases every position forced out by the reorder depth,
// emitting a single gap event per contiguous missing run. No packet data is
// invented for gaps.
func (w *Window) closeMature(triggerOffset int64) []Event {
	var events []Event
	for w.highestExp-w.nextExp > w.maxReorder {
		if p, ok := w.buf[w.nextExp]; ok {
			delete(w.buf, w.nextExp)
			events = append(events, Event{
				Kind: EventPacket, Packet: p, Offset: p.Offset, PrevOffset: w.lastOffset,
			})
			w.lastOffset = p.Offset
			w.nextExp++
			continue
		}
		// Accumulate the whole contiguous missing run, stopping at the
		// first buffered packet or once the window no longer forces closure.
		runStart := w.nextExp
		for w.highestExp-w.nextExp > w.maxReorder {
			if _, ok := w.buf[w.nextExp]; ok {
				break
			}
			w.nextExp++
		}
		events = append(events, Event{
			Kind: EventGap, GapStart: runStart, GapEnd: w.nextExp - 1,
			Offset: triggerOffset, PrevOffset: w.lastOffset,
		})
	}
	return events
}

// Flush closes the window at end of stream: remaining buffered packets are
// released in order and the still-open missing runs between them are
// reported. Nothing beyond the highest accepted sequence is invented.
func (w *Window) Flush() []Event {
	var events []Event
	for w.nextExp <= w.highestExp {
		if p, ok := w.buf[w.nextExp]; ok {
			delete(w.buf, w.nextExp)
			events = append(events, Event{
				Kind: EventPacket, Packet: p, Offset: p.Offset, PrevOffset: w.lastOffset,
			})
			w.lastOffset = p.Offset
			w.nextExp++
			continue
		}
		runStart := w.nextExp
		for w.nextExp <= w.highestExp {
			if _, ok := w.buf[w.nextExp]; ok {
				break
			}
			w.nextExp++
		}
		events = append(events, Event{
			Kind: EventGap, GapStart: runStart, GapEnd: w.nextExp - 1,
			Offset: w.lastOffset, PrevOffset: w.lastOffset,
		})
	}
	return events
}
