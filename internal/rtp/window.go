// Package rtp reorders and deduplicates a stream of RTP packets and reports
// loss as gap events with a sequence range and a media time range.
//
// The window is deliberately small and deterministic. Packets are buffered
// until the sequence prefix can be emitted in order; duplicates are dropped;
// a missing sequence number only becomes a gap once the window has moved past
// it, so a late packet that still fits inside the reorder depth is reordered
// rather than reported lost.
package rtp

import (
	"fmt"

	"mediasync/internal/clock"
	"mediasync/internal/mserr"
)

// Limits bounds window memory and accepted packet size.
type Limits struct {
	// MaxWindow is the largest number of buffered packets.
	MaxWindow int
	// ReorderDepth is how many out-of-order packets the window tolerates
	// before it declares the missing prefix lost. It must be <= MaxWindow.
	ReorderDepth int
	// MaxPayload bounds a single payload in bytes.
	MaxPayload int
}

// DefaultLimits returns conservative defaults: 4096 buffered packets, a
// 16-packet reorder depth and 1500-byte payloads.
func DefaultLimits() Limits {
	return Limits{MaxWindow: 4096, ReorderDepth: 16, MaxPayload: 1500}
}

// Packet is the subset of an RTP packet mediasync keeps. Offset is the
// presentation time of the packet in canonical ticks.
type Packet struct {
	Seq       uint16
	Timestamp uint32
	Payload   []byte
	Marker    bool
	Offset    int64
}

// Stats summarises window processing.
type Stats struct {
	Received   int64
	Duplicates int64
	Late       int64
	Emitted    int64
	Missing    int64
	Gaps       int64
}

// Gap is a run of missing sequence numbers. FirstSeq and LastSeq are
// inclusive. StartTime and EndTime are the media offsets in canonical ticks;
// EndTime is exclusive.
type Gap struct {
	Track     string
	FirstSeq  uint16
	LastSeq   uint16
	Count     int
	StartTime int64
	EndTime   int64
}

// String renders a gap for logs.
func (g Gap) String() string {
	return fmt.Sprintf("gap track=%s seq=%d..%d count=%d time=[%d,%d)", g.Track, g.FirstSeq, g.LastSeq, g.Count, g.StartTime, g.EndTime)
}

// Window reorders and deduplicates RTP packets for one logical track.
//
// Sequence comparison uses the standard half-modulo rule, so the stream may
// wrap 65535 -> 0 without being mistaken for a jump. Emission therefore
// correctly extends across a wrap.
type Window struct {
	track     string
	tb        clock.Timebase
	clockRate uint32
	lim       Limits
	period    int64

	next  uint16
	valid bool

	buf map[uint16]*Packet

	stats Stats
	gaps  []Gap
}

// New creates a window for one logical track. tb is the canonical timebase
// and clockRate is the RTP timestamp clock (90000 for video, 48000 for
// common audio). firstSeq is the first sequence number expected.
func New(track string, tb clock.Timebase, clockRate uint32, firstSeq uint16, lim Limits) (*Window, error) {
	if clockRate == 0 {
		return nil, mserr.New(mserr.OutOfBounds, "rtp.new", "clock rate must be positive").WithTrack(track)
	}
	if err := tb.Validate(); err != nil {
		return nil, err
	}
	if lim.MaxWindow <= 0 || lim.MaxPayload <= 0 {
		return nil, mserr.New(mserr.OutOfBounds, "rtp.new", "window and payload limits must be positive").WithTrack(track)
	}
	if lim.ReorderDepth < 0 || lim.ReorderDepth > lim.MaxWindow {
		return nil, mserr.New(mserr.OutOfBounds, "rtp.new",
			"reorder depth %d outside [0,%d]", lim.ReorderDepth, lim.MaxWindow).WithTrack(track)
	}
	period, err := tb.Convert(20, 1000) // default 20 ms packet
	if err != nil {
		return nil, err
	}
	return &Window{
		track: track, tb: tb, clockRate: clockRate, lim: lim, period: period,
		next: firstSeq, valid: true, buf: make(map[uint16]*Packet),
	}, nil
}

// SetPacketPeriod declares the nominal packet period in milliseconds. It is
// used only to bound the tick range of a gap that has no surrounding
// timestamps; gaps bounded by a real timestamp use the exact tick.
func (w *Window) SetPacketPeriod(ms int64) error {
	if ms <= 0 {
		return mserr.New(mserr.OutOfBounds, "rtp.period", "period must be positive, got %d", ms).WithTrack(w.track)
	}
	p, err := w.tb.Convert(ms, 1000)
	if err != nil {
		return err
	}
	w.period = p
	return nil
}

// Push buffers one packet. Duplicates are counted and dropped. A packet whose
// sequence is already behind the emission point is counted as late. Pushing
// more than MaxWindow distinct packets fails with OutOfBounds.
func (w *Window) Push(p Packet) error {
	if len(p.Payload) > w.lim.MaxPayload {
		return mserr.New(mserr.OutOfBounds, "rtp.push",
			"payload %d exceeds limit %d", len(p.Payload), w.lim.MaxPayload).
			WithTrack(w.track).WithTick(p.Offset)
	}
	w.stats.Received++
	if _, dup := w.buf[p.Seq]; dup {
		w.stats.Duplicates++
		return nil
	}
	if p.Seq != w.next && seqDistance(p.Seq, w.next) < 0 {
		// At or behind the emission point: a duplicate of an emitted packet
		// or a packet too late to reorder.
		w.stats.Duplicates++
		return nil
	}
	cp := p
	cp.Payload = append([]byte(nil), p.Payload...)
	w.buf[p.Seq] = &cp
	if len(w.buf) > w.lim.MaxWindow {
		delete(w.buf, p.Seq)
		return mserr.New(mserr.OutOfBounds, "rtp.push",
			"window overflow: more than %d buffered packets", w.lim.MaxWindow).WithTrack(w.track)
	}
	return nil
}

// seqDistance returns the signed 16-bit distance a-b. A positive result means
// a is after b within half the sequence space.
func seqDistance(a, b uint16) int { return int(int16(a - b)) }

// Drain emits contiguous packets. When final is false it stops at the first
// hole that is not yet forced out (fewer than ReorderDepth packets buffered
// beyond it). When final is true or the hole is forced out, the hole becomes
// a Gap and emission resumes at the next buffered sequence.
func (w *Window) Drain(final bool) ([]Packet, []Gap) {
	var out []Packet
	var gaps []Gap
	for {
		if p, ok := w.buf[w.next]; ok {
			delete(w.buf, w.next)
			out = append(out, *p)
			w.stats.Emitted++
			w.next++
			continue
		}
		if len(w.buf) == 0 {
			break
		}
		nextSeq, pending, ok := w.nearestAfter(w.next)
		if !ok {
			break
		}
		if !final && pending < w.lim.ReorderDepth {
			break
		}
		g := w.buildGap(w.next, nextSeq-1)
		gaps = append(gaps, g)
		w.stats.Missing += int64(g.Count)
		w.stats.Gaps++
		w.next = nextSeq
	}
	w.gaps = append(w.gaps, gaps...)
	return out, gaps
}

// nearestAfter returns the closest buffered sequence after start and how many
// buffered packets lie at or after it.
func (w *Window) nearestAfter(start uint16) (uint16, int, bool) {
	var best uint16
	found := false
	bestD := 0
	pending := 0
	for seq := range w.buf {
		d := seqDistance(seq, start)
		if d <= 0 {
			continue
		}
		pending++
		if !found || d < bestD {
			best, bestD, found = seq, d, true
		}
	}
	return best, pending, found
}

// buildGap constructs the gap for the inclusive range lo..hi. The time range
// is anchored on the packet immediately after the gap when it is available;
// otherwise the nominal period is used.
func (w *Window) buildGap(lo, hi uint16) Gap {
	count := seqDistance(hi, lo) + 1
	var start, end int64
	if after, ok := w.buf[hi+1]; ok {
		// The first missing packet precedes `after` by count periods.
		start = after.Offset - int64(count)*w.period
		if start < 0 {
			start = 0
		}
		end = after.Offset
		if end < start {
			end = start
		}
	} else {
		start = 0
		end = int64(count) * w.period
	}
	return Gap{Track: w.track, FirstSeq: lo, LastSeq: hi, Count: count, StartTime: start, EndTime: end}
}

// Flush finalises the stream: contiguous packets are emitted, every remaining
// hole is reported, and buffered packets after the last hole are still
// released in order. Packets missing after the highest received sequence
// cannot be detected and are not invented.
func (w *Window) Flush() ([]Packet, []Gap) {
	out, gaps := w.Drain(true)
	for len(w.buf) > 0 {
		nextSeq, _, ok := w.nearestAfter(w.next)
		if !ok {
			break
		}
		g := w.buildGap(w.next, nextSeq-1)
		gaps = append(gaps, g)
		w.stats.Missing += int64(g.Count)
		w.stats.Gaps++
		w.next = nextSeq
		out2, gaps2 := w.Drain(true)
		out = append(out, out2...)
		gaps = append(gaps, gaps2...)
	}
	w.gaps = append(w.gaps, gaps...)
	return out, gaps
}

// Stats returns a copy of the running counters.
func (w *Window) Stats() Stats { return w.stats }

// Gaps returns every gap emitted so far, in emission order.
func (w *Window) Gaps() []Gap { return append([]Gap(nil), w.gaps...) }

// Next returns the next expected sequence number and whether the window has
// seen any input.
func (w *Window) Next() (uint16, bool) { return w.next, w.stats.Received > 0 }
