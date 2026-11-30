// Package rtp extends 16-bit RTP sequence numbers, reorders packets inside a
// configurable window, and records duplicates and final gaps. Missing
// sequence numbers are reported as gaps: this package never synthesizes
// packets or audio.
package rtp

import (
	"rtrepair/internal/model"
)

// maxReorderWindow bounds memory: at most this many packets wait to be
// reordered at any time, and the seen-set retains at most one 16-bit cycle.
const maxReorderWindow = 1 << 16

// Outcome classifies a Push result.
type Outcome int

const (
	// OutcomeOrdered is emitted (possibly with more packets in Result.Emitted).
	OutcomeOrdered Outcome = iota
	// OutcomeBuffered arrived early and waits inside the reorder window.
	OutcomeBuffered
	// OutcomeDuplicate repeats an already observed extended sequence number.
	OutcomeDuplicate
	// OutcomeLate missed its window and cannot be placed on the timeline.
	OutcomeLate
)

// Result is what Push returns. Emitted, when non-nil, holds packets released
// in extended-sequence order (possibly several after a burst resolves).
type Result struct {
	Outcome Outcome
	Emitted []*model.PacketRecord
	// NewGaps are sequence numbers finalized by this push; offsets point at
	// the packet that aged them out.
	NewGaps []model.Gap
	// Wrap is non-nil once when a 16-bit rollover is first observed.
	Wrap *WrapEvent
}

// WrapEvent records a detected sequence-number rollover.
type WrapEvent struct {
	BeforeSeq uint16
	AfterSeq  uint16
	Offset    int64
}

// Reorderer is stateful and fed packets in arrival order.
type Reorderer struct {
	window      int
	initialized bool
	maxSeq      uint64 // highest extended sequence ever observed
	next        uint64 // next expected extended sequence number
	buf         map[uint64]*model.PacketRecord
	seen        map[uint64]struct{}
	dupCount    uint64
	lateCount   uint64
	wrapCount   uint64
	gapCount    uint64
}

// NewReorderer builds a reorderer. window is the maximum reorder distance in
// packets (clamped internally to maxReorderWindow).
func NewReorderer(window int) *Reorderer {
	if window <= 0 {
		window = 1
	}
	if window > maxReorderWindow {
		window = maxReorderWindow
	}
	return &Reorderer{
		window: window,
		buf:    make(map[uint64]*model.PacketRecord),
		seen:   make(map[uint64]struct{}),
	}
}

// Push classifies one arriving packet and releases any now-ordered packets.
func (r *Reorderer) Push(p *model.PacketRecord) Result {
	seq16 := p.Header.SequenceNumber
	if !r.initialized {
		// RFC 3550: first observed packet seeds the extended sequence.
		r.initialized = true
		r.maxSeq = uint64(seq16)
		r.next = r.maxSeq
		r.buf[r.next] = p
		r.seen[r.next] = struct{}{}
		return r.drain(p.Offset)
	}

	ext, wrap := r.extend(seq16)
	if wrap != nil {
		wrap.Offset = p.Offset
	}
	res := Result{Wrap: wrap}
	if _, ok := r.seen[ext]; ok {
		r.dupCount++
		res.Outcome = OutcomeDuplicate
		return res
	}
	if ext < r.next {
		// Never seen, but its position on the timeline has already passed.
		r.lateCount++
		res.Outcome = OutcomeLate
		return res
	}
	r.seen[ext] = struct{}{}
	if ext > r.maxSeq {
		r.maxSeq = ext
	}
	r.buf[ext] = p
	// Always attempt to drain: a new high-water packet may age out a gap and
	// release buffered packets even if it did not fill the current hole.
	res = r.drain(p.Offset)
	if len(res.Emitted) == 0 && len(res.NewGaps) == 0 {
		res.Outcome = OutcomeBuffered
	}
	return res
}

// extend maps a 16-bit sequence number into the extended 48-bit space.
func (r *Reorderer) extend(seq16 uint16) (uint64, *WrapEvent) {
	base := r.maxSeq
	high := base &^ 0xffff
	low := base & 0xffff
	var ext uint64
	// RFC 3550 A.1: the (wrapping) unsigned 16-bit distance classifies
	// rollover vs. ordinary reordering around the current maximum.
	delta := uint16(uint32(seq16) - uint32(uint16(low)))
	const maxDistance uint16 = 1 << 15
	switch {
	case delta == 0:
		// duplicate of the current maximum
		ext = r.maxSeq
	case delta > maxDistance:
		// large positive distance: packet belongs to an older cycle
		if high >= 0x10000 {
			ext = high - 0x10000 + uint64(seq16)
		} else {
			ext = uint64(seq16)
		}
	case uint64(seq16) < low:
		// small positive distance across the 16-bit boundary: true rollover
		ext = high + 0x10000 + uint64(seq16)
	default:
		ext = high + uint64(seq16)
	}
	var wrap *WrapEvent
	if delta > 0 && uint64(seq16) < low {
		r.wrapCount++
		wrap = &WrapEvent{BeforeSeq: uint16(r.maxSeq), AfterSeq: seq16}
	}
	return ext, wrap
}

// drain releases everything that can now leave the window in extended
// sequence order: contiguous runs first, then gaps whose window expired,
// which in turn unlock further buffered packets.
func (r *Reorderer) drain(ageOffset int64) Result {
	res := Result{Outcome: OutcomeOrdered}
	// Loop so that a released run followed by another aged-out gap unlocks
	// the next run in the same push.
	for {
		if p, ok := r.buf[r.next]; ok {
			p.ExtSeq = r.next
			res.Emitted = append(res.Emitted, p)
			delete(r.buf, r.next)
			r.next++
			continue
		}
		// Missing at r.next: wait until maxSeq is strictly past the window.
		if r.maxSeq > r.next+uint64(r.window) {
			res.NewGaps = append(res.NewGaps, model.Gap{ExtendedSeq: r.next, AtOffset: ageOffset})
			r.gapCount++
			r.next++
			continue
		}
		break
	}
	r.pruneSeen()
	return res
}

// pruneSeen keeps the duplicate-detection set within one 16-bit cycle behind
// the current timeline head.
func (r *Reorderer) pruneSeen() {
	if r.next <= maxReorderWindow {
		return
	}
	floor := r.next - maxReorderWindow
	for k := range r.seen {
		if k < floor {
			delete(r.seen, k)
		}
	}
}

// Flush ends the stream: release everything still buffered in order and
// declare every remaining missing sequence a gap. It may be called once.
func (r *Reorderer) Flush() ([]*model.PacketRecord, []model.Gap) {
	if !r.initialized {
		return nil, nil
	}
	var out []*model.PacketRecord
	var gaps []model.Gap
	for ext := r.next; ext <= r.maxSeq; ext++ {
		if p, ok := r.buf[ext]; ok {
			p.ExtSeq = ext
			out = append(out, p)
			delete(r.buf, ext)
		} else {
			gaps = append(gaps, model.Gap{ExtendedSeq: ext, AtOffset: -1})
			r.gapCount++
		}
	}
	r.next = r.maxSeq + 1
	return out, gaps
}

// Duplicates returns the total duplicate-packet count.
func (r *Reorderer) Duplicates() uint64 { return r.dupCount }

// Late returns the count of packets that missed their reorder window.
func (r *Reorderer) Late() uint64 { return r.lateCount }

// Gaps returns finalized missing-sequence count.
func (r *Reorderer) Gaps() uint64 { return r.gapCount }

// Wraps returns the number of observed 16-bit rollovers.
func (r *Reorderer) Wraps() uint64 { return r.wrapCount }

// Buffered returns how many packets currently wait (memory bound).
func (r *Reorderer) Buffered() int { return len(r.buf) }
