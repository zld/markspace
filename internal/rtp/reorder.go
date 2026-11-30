// Package rtp performs sequence-window reordering over RTP packets before
// they reach the transport-stream scanner. The reorderer is the only place
// that changes packet order: it commits packets strictly in increasing
// sequence order, never rewrites a committed packet, and never fabricates
// payload for a gap. A gap is reported as loss and the emitted stream simply
// skips those sequence numbers.
package rtp

import (
	"fmt"
	"sort"

	"github.com/pion/rtp"

	"tsregress/internal/fault"
)

// Packet is one input packet as read from a fixture or capture. Ordinal is
// the arrival index; Offset is the byte offset in the source stream.
type Packet struct {
	Ordinal uint64
	Offset  int64
	Seq     uint16
	Payload []byte
	Marker  bool
	// BitrateBPS is the sender bandwidth estimate in force when this packet
	// arrived. It only modulates the wait window.
	BitrateBPS int64
}

// Output is a committed packet in delivery order.
type Output struct {
	Seq       uint16
	Ordinal   uint64
	Offset    int64
	Payload   []byte
	Marker    bool
	GapBefore uint32
}

// Stats are deterministic counters for the terminal summary.
type Stats struct {
	Received   uint64
	Committed  uint64
	Duplicates uint64
	Reordered  uint64
	Lost       uint64
	Late       uint64
	Window     int
}

// Options configure the reorderer. Zero values select defaults.
type Options struct {
	MinWindow        int
	MaxWindow        int
	NominalWindow    int
	HighBandwidthBPS int64
	LowBandwidthBPS  int64
	OnEvent          func(fault.Event)
}

// Reorderer holds not-yet-committed packets inside a sliding sequence window.
type Reorderer struct {
	opts    Options
	window  int
	next    uint16
	started bool
	held    map[uint16]*Packet
	stats   Stats
	pending []Output
	events  []fault.Event
	// lostRanges remembers sequence ranges declared lost while still recent
	// enough to receive a late arrival. A packet landing in one of them is
	// late, not a retransmission. The list is pruned to recent entries so
	// memory does not grow with stream length.
	lostRanges []seqRange
	// nextUnwrapped tracks the frontier on a monotonic 64-bit sequence
	// count so lost ranges stay comparable across 16-bit sequence wrap.
	nextUnwrapped int64
	// maxSeen is the highest unwrapped sequence number received so far. An
	// arrival below it is genuinely out of order; an arrival above it that
	// is merely ahead of the frontier is the far edge of a hole, and the
	// hole itself is reported once as loss.
	maxSeen int64
	haveMax bool
}

// seqRange is a half-open run of sequence numbers declared lost.
type seqRange struct {
	lo, hi int64  // lo inclusive, hi exclusive, in unwrapped sequence space
	forget uint64 // receive count at which the entry is pruned
}

// New returns a reorderer with the supplied options.
func New(opts Options) *Reorderer {
	if opts.MinWindow <= 0 {
		opts.MinWindow = 8
	}
	if opts.MaxWindow <= 0 {
		opts.MaxWindow = 512
	}
	if opts.MaxWindow < opts.MinWindow {
		opts.MaxWindow = opts.MinWindow
	}
	if opts.NominalWindow <= 0 {
		opts.NominalWindow = 64
	}
	if opts.HighBandwidthBPS <= 0 {
		opts.HighBandwidthBPS = 8_000_000
	}
	if opts.LowBandwidthBPS <= 0 {
		opts.LowBandwidthBPS = 200_000
	}
	r := &Reorderer{opts: opts, window: opts.NominalWindow, held: make(map[uint16]*Packet)}
	r.clampWindow()
	return r
}

func (r *Reorderer) clampWindow() {
	if r.window < r.opts.MinWindow {
		r.window = r.opts.MinWindow
	}
	if r.window > r.opts.MaxWindow {
		r.window = r.opts.MaxWindow
	}
}

// Window reports the current adaptive wait window in packets.
func (r *Reorderer) Window() int { return r.window }

// Stats returns a snapshot of the counters.
func (r *Reorderer) Stats() Stats {
	s := r.stats
	s.Window = r.window
	return s
}

// Events returns every anomaly observed so far, in detection order.
func (r *Reorderer) Events() []fault.Event {
	out := make([]fault.Event, len(r.events))
	copy(out, r.events)
	return out
}

func (r *Reorderer) emit(ev fault.Event) {
	r.events = append(r.events, ev)
	if r.opts.OnEvent != nil {
		r.opts.OnEvent(ev)
	}
}

// EmitNew appends every not-yet-emitted event to dst and clears the log, so
// a checkpoint carries each event exactly once.
func (r *Reorderer) EmitNew(dst []fault.Event) []fault.Event {
	dst = append(dst, r.events...)
	r.events = r.events[:0]
	return dst
}

// adaptWindow adjusts waiting time in response to bandwidth drift. Higher
// bandwidth means packets arrive faster, so a smaller ordinal window already
// covers the same wall-clock jitter; lower bandwidth needs a larger window.
// Adaptation never reorders anything already committed.
func (r *Reorderer) adaptWindow(bps int64) {
	if bps <= 0 {
		return
	}
	lo, hi := r.opts.LowBandwidthBPS, r.opts.HighBandwidthBPS
	if hi <= lo {
		return
	}
	if bps < lo {
		bps = lo
	}
	if bps > hi {
		bps = hi
	}
	frac := float64(bps-lo) / float64(hi-lo)
	w := float64(r.opts.MaxWindow) - frac*float64(r.opts.MaxWindow-r.opts.MinWindow)
	r.window = int(w + 0.5)
	r.clampWindow()
}

// ahead returns how many sequence numbers s is ahead of next. Values larger
// than aheadMax are treated as behind the frontier (modular wrap) and return
// aheadUnknown.
const aheadMax = 0x4000

const aheadUnknown = ^uint32(0)

func ahead(next, s uint16) uint32 {
	d := uint32(s - next)
	if d > aheadMax {
		return aheadUnknown
	}
	return d
}

// declareLost records the sequence range [lo, hi) as permanently lost,
// emits one gap event for it and remembers it briefly so that a packet
// arriving there later is classified as late rather than a retransmission.
// It never creates output and never changes the commit frontier.
func (r *Reorderer) declareLost(lo, hi uint16, ref *Packet, reason string) {
	if lo == hi {
		return
	}
	n := uint32(hi - lo)
	if ahead(lo, hi) == aheadUnknown {
		// lo..hi spans a modular wrap in the tiny range we use it for only
		// when hi wraps past 65535; treat the wrapped tail explicitly.
		n = uint32(hi - lo) // same low 32-bit difference is still correct
	}
	r.stats.Lost += uint64(n)
	unwrappedLo := r.unwrapped(lo)
	r.lostRanges = append(r.lostRanges, seqRange{
		lo: unwrappedLo, hi: unwrappedLo + int64(n),
		forget: r.stats.Received + 4096,
	})
	r.emit(fault.Event{
		Code: fault.CodeRTPGap, Source: fault.SourceRTP, Severity: fault.SevWarning,
		Recovery: fault.RecoveredContinued, PacketOffset: ref.Offset, Ordinal: ref.Ordinal,
		Span:   fault.Interval{Start: ref.Ordinal, End: ref.Ordinal + 1},
		Detail: fmt.Sprintf("%s: seq %d..%d lost (%d)", reason, lo, uint16(hi-1), n),
		Extra: map[string]string{
			"lost_lo": fmt.Sprintf("%d", lo),
			"lost_hi": fmt.Sprintf("%d", uint16(hi-1)),
			"lost":    fmt.Sprintf("%d", n),
		},
	})
}

// unwrapped maps a 16-bit sequence number onto a monotonic counter near the
// current frontier so lost ranges remain comparable across a sequence wrap.
// It may be negative for numbers below the start of the stream.
func (r *Reorderer) unwrapped(s uint16) int64 {
	if !r.started {
		return int64(s)
	}
	return r.nextUnwrapped + int64(int16(s-r.next))
}

func (r *Reorderer) wasDeclaredLost(s uint16) bool {
	u := r.unwrapped(s)
	for _, lr := range r.lostRanges {
		if u >= lr.lo && u < lr.hi {
			return true
		}
	}
	return false
}

func (r *Reorderer) pruneLost() {
	keep := r.lostRanges[:0]
	for _, lr := range r.lostRanges {
		if lr.forget > r.stats.Received {
			keep = append(keep, lr)
		}
	}
	r.lostRanges = keep
}

// noteSeen records the highest sequence number observed in arrival order.
func (r *Reorderer) noteSeen(s uint16) {
	u := r.unwrapped(s)
	if !r.haveMax || u > r.maxSeen {
		r.maxSeen = u
		r.haveMax = true
	}
}

func (r *Reorderer) advanceFrontier(seq uint16) {
	u := r.unwrapped(seq)
	r.next = seq
	r.nextUnwrapped = u
}

// Push accepts one packet in arrival order and returns packets that became
// deliverable. The returned slice is owned by the caller.
func (r *Reorderer) Push(p *Packet) []Output {
	r.stats.Received++
	r.adaptWindow(p.BitrateBPS)
	r.pruneLost()

	if !r.started {
		r.started = true
		r.advanceFrontier(p.Seq)
	}

	d := ahead(r.next, p.Seq)
	if d == aheadUnknown {
		// At or below the commit frontier. Data already committed is never
		// reordered; a retransmission is counted once and a packet landing
		// in a range we already declared lost is recorded as late.
		kind := fault.CodeRTPDuplicate
		sev := fault.SevInfo
		if r.wasDeclaredLost(p.Seq) {
			kind = fault.CodeRTPLate
			sev = fault.SevWarning
			r.stats.Late++
		} else {
			r.stats.Duplicates++
		}
		r.emit(fault.Event{
			Code: kind, Source: fault.SourceRTP, Severity: sev,
			Recovery: fault.RecoveredContinued, PacketOffset: p.Offset,
			Ordinal: p.Ordinal, Span: fault.Interval{Start: p.Ordinal, End: p.Ordinal + 1},
			Detail: fmt.Sprintf("seq %d is behind commit frontier %d", p.Seq, r.next),
			Extra: map[string]string{
				"seq": fmt.Sprintf("%d", p.Seq), "next": fmt.Sprintf("%d", r.next),
			},
		})
		return r.drain()
	}

	if d < uint32(r.window) {
		if _, dup := r.held[p.Seq]; dup {
			r.stats.Duplicates++
			r.emit(fault.Event{
				Code: fault.CodeRTPDuplicate, Source: fault.SourceRTP, Severity: fault.SevInfo,
				Recovery: fault.RecoveredNone, PacketOffset: p.Offset, Ordinal: p.Ordinal,
				Span:   fault.Interval{Start: p.Ordinal, End: p.Ordinal + 1},
				Detail: fmt.Sprintf("duplicate held seq %d", p.Seq),
				Extra:  map[string]string{"seq": fmt.Sprintf("%d", p.Seq)},
			})
			return nil
		}
		// A packet whose sequence number is below one already received is
		// genuinely out of order; a packet merely ahead of the frontier is
		// the far edge of a hole, which the hole report already covers.
		u := r.unwrapped(p.Seq)
		if r.haveMax && u < r.maxSeen {
			r.stats.Reordered++
			r.emit(fault.Event{
				Code: fault.CodeRTPReordered, Source: fault.SourceRTP, Severity: fault.SevInfo,
				Recovery: fault.RecoveredContinued, PacketOffset: p.Offset, Ordinal: p.Ordinal,
				Span:   fault.Interval{Start: p.Ordinal, End: p.Ordinal + 1},
				Detail: fmt.Sprintf("seq %d arrived %d ahead of expected %d", p.Seq, d, r.next),
				Extra:  map[string]string{"seq": fmt.Sprintf("%d", p.Seq), "ahead": fmt.Sprintf("%d", d)},
			})
		}
		r.noteSeen(p.Seq)
		r.held[p.Seq] = p
		r.drainContiguous()
		r.expireWindow()
		return r.drain()
	}

	// Outside the wait window: the hole in front of p.Seq is final loss.
	// Commit everything already held below p.Seq with its own gap records,
	// then commit p and reopen the frontier after it.
	// Commit any held packets below p first so the remaining hole can be
	// declared lost without covering data we actually have.
	r.noteSeen(p.Seq)
	r.advanceTo(p.Seq, true)
	r.declareLost(r.next, p.Seq, p, fmt.Sprintf("window %d exceeded", r.window))
	r.commit(p, 0)
	r.advanceFrontier(uint16(p.Seq + 1))
	r.drainContiguous()
	r.expireWindow()
	return r.drain()
}

// advanceTo commits every held packet strictly before seq in ascending
// order. Missing numbers immediately before each committed packet are
// recorded as loss; nothing is synthesized.
func (r *Reorderer) advanceTo(seq uint16, declare bool) {
	for {
		best := -1
		var bestD uint32
		limit := ahead(r.next, seq)
		for s := range r.held {
			d := ahead(r.next, s)
			if d == aheadUnknown || d >= limit {
				continue
			}
			if best < 0 || d < bestD {
				best, bestD = int(s), d
			}
		}
		if best < 0 {
			return
		}
		s := uint16(best)
		p := r.held[s]
		delete(r.held, s)
		if bestD > 0 && declare {
			r.declareLost(r.next, s, p, "hole before held packet")
		}
		r.commit(p, bestD)
		r.advanceFrontier(uint16(s + 1))
	}
}

// expireWindow declares loss for a front hole once the earliest held packet
// has waited a full window. It never touches committed data.
func (r *Reorderer) expireWindow() {
	for {
		best := -1
		var bestD uint32
		for s := range r.held {
			d := ahead(r.next, s)
			if d == ^uint32(0) {
				continue
			}
			if best < 0 || d < bestD {
				best, bestD = int(s), d
			}
		}
		if best < 0 || bestD < uint32(r.window) {
			return
		}
		p := r.held[uint16(best)]
		delete(r.held, uint16(best))
		r.declareLost(r.next, p.Seq, p, fmt.Sprintf("wait window %d expired", r.window))
		r.commit(p, bestD)
		r.advanceFrontier(uint16(p.Seq + 1))
		r.drainContiguous()
	}
}

func (r *Reorderer) drainContiguous() {
	for {
		p, ok := r.held[r.next]
		if !ok {
			return
		}
		delete(r.held, r.next)
		r.commit(p, 0)
		r.advanceFrontier(r.next + 1)
	}
}

// Flush commits every held packet in sequence order and reports tail loss.
func (r *Reorderer) Flush() []Output {
	seqs := make([]uint16, 0, len(r.held))
	for s := range r.held {
		seqs = append(seqs, s)
	}
	sort.Slice(seqs, func(i, j int) bool {
		return ahead(r.next, seqs[i]) < ahead(r.next, seqs[j])
	})
	for _, s := range seqs {
		p, ok := r.held[s]
		if !ok {
			continue
		}
		d := ahead(r.next, s)
		if d == aheadUnknown {
			delete(r.held, s)
			r.stats.Duplicates++
			continue
		}
		if d > 0 {
			r.declareLost(r.next, s, p, "tail gap")
		}
		delete(r.held, s)
		r.commit(p, d)
		r.advanceFrontier(uint16(s + 1))
	}
	return r.drain()
}

func (r *Reorderer) commit(p *Packet, gap uint32) {
	r.stats.Committed++
	r.pending = append(r.pending, Output{
		Seq: p.Seq, Ordinal: p.Ordinal, Offset: p.Offset,
		Payload: p.Payload, Marker: p.Marker, GapBefore: gap,
	})
}

func (r *Reorderer) drain() []Output {
	if len(r.pending) == 0 {
		return nil
	}
	out := r.pending
	r.pending = nil
	return out
}

// Parse decodes one RTP packet from raw bytes. A malformed packet yields an
// event with an unknown PID and is never invented into the stream.
func Parse(ordinal uint64, offset int64, raw []byte) (*Packet, *fault.Event) {
	var p rtp.Packet
	if err := p.Unmarshal(raw); err != nil {
		ev := fault.Event{
			Code: fault.CodeRTPBadPacket, Source: fault.SourceRTP, Severity: fault.SevError,
			Recovery: fault.RecoveredContinued, PacketOffset: offset, Ordinal: ordinal,
			Span:   fault.Interval{Start: ordinal, End: ordinal + 1},
			Detail: fmt.Sprintf("rtp unmarshal: %v", err),
		}
		return nil, &ev
	}
	return &Packet{
		Ordinal: ordinal, Offset: offset, Seq: p.SequenceNumber,
		Payload: p.Payload, Marker: p.Marker,
	}, nil
}
