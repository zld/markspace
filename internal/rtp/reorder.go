package ing

import "regress/internal"

// DefaultWindow is the sequence-number window width in packets. A packet is
// accepted while its distance from the highest extended sequence seen stays
// inside the window; anything older is a late arrival that cannot be placed
// without fabricating position, so it is recorded as an unrecoverable gap.
const DefaultWindow = 512

// Outcome classifies one input RTP packet after reordering.
type Outcome int

const (
	// OutcomeOrdered means the packet was accepted and either emitted now
	// or retained inside the window for in-order emission.
	OutcomeOrdered Outcome = iota
	// OutcomeDuplicate means the extended sequence number was already seen.
	OutcomeDuplicate
	// OutcomeLate means the packet fell outside the window: it arrived too
	// late to be ordered and is recorded as a gap, not dropped silently.
	OutcomeLate
	// OutcomeJump means the packet was far enough ahead that everything
	// between the next expected position and it became an unrecoverable gap.
	OutcomeJump
)

func (o Outcome) String() string {
	switch o {
	case OutcomeOrdered:
		return "ordered"
	case OutcomeDuplicate:
		return "duplicate"
	case OutcomeLate:
		return "late"
	case OutcomeJump:
		return "jump"
	default:
		return "unknown"
	}
}

// Packet is an accepted packet positioned on a per-SSRC extended sequence
// timeline. ExtSeq unwraps the 16-bit sequence number monotonically across
// wraparound so ordering stays stable.
type Packet struct {
	SSRC    uint32
	Seq     uint16
	ExtSeq  uint64
	RTPTS   uint32
	Marker  bool
	Offset  int64
	Payload []byte
}

// Gap is a contiguous run of missing extended sequence numbers, inclusive.
// A gap is never filled with fabricated packets.
type Gap struct {
	SSRC  uint32
	Start uint64
	End   uint64
}

// Count returns the number of missing packets in the gap.
func (g Gap) Count() uint64 {
	if g.End < g.Start {
		return 0
	}
	return g.End - g.Start + 1
}

// TrackStats accumulates per-SSRC reorder accounting.
type TrackStats struct {
	SSRC        uint32
	Received    uint64
	Ordered     uint64
	Duplicate   uint64
	Late        uint64
	GapPackets  uint64
	Gaps        uint64
	FirstExtSeq uint64
	LastExtSeq  uint64
	Wraps       uint64
}

type track struct {
	stats     TrackStats
	started   bool
	highest   uint64
	next      uint64
	pending   map[uint64]*Packet
	seen      map[uint64]struct{} // accepted ext seqs inside the window
	gaps      []Gap
	open      *Gap
	prevEpoch uint64
}

// Reorderer orders packets per SSRC using a fixed sequence window. Only the
// window of not-yet-contiguous packets is retained, so memory stays bounded
// by the window size per SSRC regardless of stream length.
type Reorderer struct {
	window int
	tracks map[uint32]*track
	order  []uint32
	sorted bool
}

// NewReorderer builds a reorderer with the given window size. Zero selects
// DefaultWindow; negative values and values beyond the 16-bit sequence space
// are parameter errors.
func NewReorderer(window int) (*Reorderer, error) {
	if window < 0 {
		return nil, core.NewError(core.CodeParamInvalid, core.PhaseReorder,
			"reorder window %d must not be negative", window)
	}
	if window == 0 {
		window = DefaultWindow
	}
	if window > 65535 {
		return nil, core.NewError(core.CodeParamInvalid, core.PhaseReorder,
			"reorder window %d exceeds the 16-bit sequence space", window)
	}
	return &Reorderer{window: window, tracks: make(map[uint32]*track)}, nil
}

// Window returns the effective window size.
func (r *Reorderer) Window() int { return r.window }

func (r *Reorderer) track(ssrc uint32) *track {
	t := r.tracks[ssrc]
	if t == nil {
		t = &track{pending: make(map[uint64]*Packet), seen: make(map[uint64]struct{})}
		r.tracks[ssrc] = t
		r.sorted = false
	}
	return t
}

// Push accepts one RTP packet and returns the packets that became contiguous
// and emit-ready, in extended-sequence order. Late and duplicate packets emit
// nothing but still update statistics and, for late packets, record a gap.
func (r *Reorderer) Push(p Packet) ([]Packet, Outcome) {
	t := r.track(p.SSRC)
	t.stats.SSRC = p.SSRC
	t.stats.Received++
	window := uint64(r.window)
	if !t.started {
		t.started = true
		ext := uint64(p.Seq)
		t.highest, t.next = ext, ext
		t.prevEpoch = ext >> 16
		t.stats.FirstExtSeq = ext
		t.stats.LastExtSeq = ext
		t.accept(p, ext)
		return t.drain(), OutcomeOrdered
	}
	ext := t.unwrap(p.Seq)
	if ext < t.next {
		if _, ok := t.seen[ext]; ok {
			t.stats.Duplicate++
			return nil, OutcomeDuplicate
		}
		// Arrived after its position was already passed: too late to
		// place. Report the hole once even if a jump already covered it.
		t.stats.Late++
		if !t.inGap(ext) {
			t.addGap(ext, ext)
		}
		return nil, OutcomeLate
	}
	if _, ok := t.pending[ext]; ok {
		t.stats.Duplicate++
		return nil, OutcomeDuplicate
	}
	// Bound retention: once the gap ahead of next reaches the window width,
	// declare it unrecoverable and emit the contiguous run rather than
	// buffering without limit behind a single lost packet.
	if ext-t.next >= window {
		t.recordHoles(ext)
		out := t.emitAllPending()
		t.next = ext
		t.highest = ext
		t.stats.LastExtSeq = ext
		t.updateEpoch()
		t.accept(p, ext)
		out = append(out, t.drain()...)
		t.prune()
		return out, OutcomeJump
	}
	if ext > t.highest {
		if ext-t.highest >= window {
			t.recordHoles(ext)
			out := t.emitAllPending()
			t.next = ext
			t.highest = ext
			t.stats.LastExtSeq = ext
			t.updateEpoch()
			t.accept(p, ext)
			out = append(out, t.drain()...)
			t.prune()
			return out, OutcomeJump
		}
		t.highest = ext
		t.stats.LastExtSeq = ext
		t.updateEpoch()
	} else if t.highest-ext >= window {
		// Inside the received range but outside the window: a late
		// arrival that cannot be placed. Record the hole.
		t.stats.Late++
		if !t.inGap(ext) {
			t.addGap(ext, ext)
		}
		return nil, OutcomeLate
	}
	t.accept(p, ext)
	out := t.drain()
	t.prune()
	return out, OutcomeOrdered
}

// accept stores a packet in the pending window.
func (t *track) accept(p Packet, ext uint64) {
	p.ExtSeq = ext
	t.stats.Ordered++
	t.pending[ext] = &p
	if t.seen != nil {
		t.seen[ext] = struct{}{}
	}
}

// updateEpoch counts a 16-bit timestamp/sequence wrap each time the highest
// extended position crosses a 2^16 boundary.
func (t *track) updateEpoch() {
	e := t.highest >> 16
	if e > t.prevEpoch {
		t.stats.Wraps += e - t.prevEpoch
	}
	t.prevEpoch = e
}

// emitAllPending emits every retained packet in extended-sequence order,
// without moving the contiguous frontier, so holes stay visible as gaps.
func (t *track) emitAllPending() []Packet {
	keys := make([]uint64, 0, len(t.pending))
	for k := range t.pending {
		keys = append(keys, k)
	}
	sortUint64(keys)
	out := make([]Packet, 0, len(keys))
	for _, k := range keys {
		out = append(out, *t.pending[k])
		delete(t.pending, k)
	}
	return out
}

// recordHoles records every gap in [next, limit-1] except positions that are
// currently retained, then clears pending. Pending positions are emitted by
// the caller in order.
func (t *track) recordHoles(limit uint64) {
	keys := make([]uint64, 0, len(t.pending))
	for k := range t.pending {
		if k >= t.next && k < limit {
			keys = append(keys, k)
		}
	}
	sortUint64(keys)
	lo := t.next
	for _, k := range keys {
		if k > lo {
			t.addGap(lo, k-1)
		}
		lo = k + 1
	}
	if limit > lo {
		t.addGap(lo, limit-1)
	}
}

// prune drops seen positions older than the window so memory stays bounded.
func (t *track) prune() {
	const keep = 8192
	if t.highest >= keep {
		cut := t.highest - keep
		for k := range t.seen {
			if k < cut {
				delete(t.seen, k)
			}
		}
	}
	if t.next >= keep {
		cut := t.next - keep
		for k := range t.pending {
			if k < cut {
				delete(t.pending, k)
			}
		}
	}
}

// drain emits every packet contiguous to next, in order.
func (t *track) drain() []Packet {
	var out []Packet
	for {
		p, ok := t.pending[t.next]
		if !ok {
			break
		}
		delete(t.pending, t.next)
		out = append(out, *p)
		t.next++
	}
	if len(out) > 0 {
		t.closeGapBefore(t.next)
	}
	return out
}

// unwrap converts a 16-bit sequence number to the extended sequence nearest
// to the highest value seen, unwrapping 16-bit wraparound.
func (t *track) unwrap(seq uint16) uint64 {
	base := t.highest &^ 0xffff
	lo := uint64(seq)
	best := base + lo
	bestD := dist(best, t.highest)
	if base >= 0x10000 {
		candidate := base - 0x10000 + lo
		if d := dist(candidate, t.highest); d < bestD {
			best, bestD = candidate, d
		}
	}
	candidate := base + 0x10000 + lo
	if d := dist(candidate, t.highest); d < bestD {
		best = candidate
	}
	return best
}

func dist(a, b uint64) uint64 {
	if a > b {
		return a - b
	}
	return b - a
}

// addGap records a missing run, merging with an adjacent open gap so that
// overlapping late-arrival reports collapse into one contiguous gap.
func (t *track) addGap(start, end uint64) {
	if end < start {
		return
	}
	if t.open != nil && start <= t.open.End+1 && end >= t.open.Start {
		if start < t.open.Start {
			t.open.Start = start
		}
		if end > t.open.End {
			t.open.End = end
		}
		return
	}
	if t.open != nil && t.open.End < start {
		t.gaps = append(t.gaps, *t.open)
	}
	g := Gap{SSRC: t.stats.SSRC, Start: start, End: end}
	t.open = &g
	t.stats.Gaps = uint64(len(t.gaps)) + 1
	t.stats.GapPackets = t.countGaps() + g.Count()
}

// closeGapBefore finalizes any open gap that lies entirely below next.
func (t *track) closeGapBefore(next uint64) {
	if t.open != nil && t.open.End < next {
		t.gaps = append(t.gaps, *t.open)
		t.open = nil
		t.stats.Gaps = uint64(len(t.gaps))
		t.stats.GapPackets = t.countGaps()
	}
}

// inGap reports whether ext already lies inside a recorded gap.
func (t *track) inGap(ext uint64) bool {
	if t.open != nil && ext >= t.open.Start && ext <= t.open.End {
		return true
	}
	for _, g := range t.gaps {
		if ext >= g.Start && ext <= g.End {
			return true
		}
	}
	return false
}

func (t *track) countGaps() uint64 {
	var n uint64
	for _, g := range t.gaps {
		n += g.Count()
	}
	return n
}

// Flush ends the stream: holes still inside the window are recorded as gaps,
// and the remaining pending packets are emitted in extended-sequence order so
// valid packets after a gap are still processed.
func (r *Reorderer) Flush() []Packet {
	ssrcs := r.SSRCs()
	var out []Packet
	for _, ssrc := range ssrcs {
		t := r.tracks[ssrc]
		if t.open != nil {
			t.gaps = append(t.gaps, *t.open)
			t.open = nil
		}
		keys := make([]uint64, 0, len(t.pending))
		for k := range t.pending {
			keys = append(keys, k)
		}
		sortUint64(keys)
		lo := t.next
		for _, k := range keys {
			if k >= lo && k < t.highest {
				t.addGap(lo, k-1)
			}
			lo = k + 1
		}
		if t.highest+1 > lo {
			t.addGap(lo, t.highest)
		}
		for _, k := range keys {
			out = append(out, *t.pending[k])
			delete(t.pending, k)
		}
		if t.open != nil {
			t.gaps = append(t.gaps, *t.open)
			t.open = nil
		}
		t.stats.Gaps = uint64(len(t.gaps))
		t.stats.GapPackets = t.countGaps()
		t.next = t.highest + 1
	}
	return out
}

// Gaps returns every finalized gap for ssrc in increasing position order.
func (r *Reorderer) Gaps(ssrc uint32) []Gap {
	t := r.tracks[ssrc]
	if t == nil {
		return nil
	}
	out := append([]Gap(nil), t.gaps...)
	if t.open != nil {
		out = append(out, *t.open)
	}
	sortGaps(out)
	return out
}

// Stats returns the per-SSRC account ordered by SSRC for determinism.
func (r *Reorderer) Stats() []TrackStats {
	out := make([]TrackStats, 0, len(r.tracks))
	for _, ssrc := range r.SSRCs() {
		t := r.tracks[ssrc]
		st := t.stats
		if t.open != nil {
			st.Gaps = uint64(len(t.gaps)) + 1
			st.GapPackets = t.countGaps() + t.open.Count()
		}
		out = append(out, st)
	}
	return out
}

// SSRCs returns the known SSRCs in ascending order.
func (r *Reorderer) SSRCs() []uint32 {
	if !r.sorted {
		r.order = r.order[:0]
		for ssrc := range r.tracks {
			r.order = append(r.order, ssrc)
		}
		sortUint32(r.order)
		r.sorted = true
	}
	return r.order
}

func sortGaps(g []Gap) {
	for i := 1; i < len(g); i++ {
		for j := i; j > 0 && (g[j].Start < g[j-1].Start || (g[j].Start == g[j-1].Start && g[j].End < g[j-1].End)); j-- {
			g[j], g[j-1] = g[j-1], g[j]
		}
	}
}

func sortUint32(s []uint32) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func sortUint64(s []uint64) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
