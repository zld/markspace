package ts

import (
	"fmt"

	"tsregress/internal/fault"
)

// ContinuityStats counts continuity anomalies by kind.
type ContinuityStats struct {
	PIDPackets      uint64
	Duplicates      uint64
	Jumps           uint64
	Gaps            uint64
	GapPackets      uint64
	Discontinuities uint64
}

// ccState is the per-PID expectation.
type ccState struct {
	have        bool
	last        uint8
	lastOrdinal uint64
	lastOffset  int64
	// dupStreak counts consecutive same-counter packets so a retransmitted
	// burst is reported once per packet but attributed as a burst.
	dupStreak uint32
}

// Continuity analyzes continuity counters per PID on packets already in
// delivery order (after RTP reordering). It separates three cases that are
// easy to conflate:
//
//	duplicate — the counter repeats the last value, i.e. the same packet
//	            content arrived twice (counted once as an anomaly, never
//	            forwarded twice by the reorderer above)
//	jump      — the counter advances past exactly one missing value, or
//	            regresses by a non-trivial amount
//	gap       — two or more consecutive counter values are missing, which
//	            marks a burst loss in the input
//
// An adaptation-field discontinuity indicator resets the expectation and is
// recorded on its own: it is an intentional splice, not damage.
type Continuity struct {
	opts   ScanOptions
	perPID map[int]*ccState
	stats  ContinuityStats
	events []fault.Event
}

// NewContinuity returns an empty continuity analyzer.
func NewContinuity(opts ScanOptions) *Continuity {
	return &Continuity{opts: opts, perPID: make(map[int]*ccState)}
}

// Stats returns the running counters.
func (c *Continuity) Stats() ContinuityStats { return c.stats }

// Events returns every continuity anomaly observed so far.
func (c *Continuity) Events() []fault.Event {
	out := make([]fault.Event, len(c.events))
	copy(out, c.events)
	return out
}

// recordJump records a discontinuity on a payload-less packet.
func (c *Continuity) recordJump(p Packet, st *ccState, why string) {
	c.stats.Jumps++
	c.emit(fault.Event{
		Code: fault.CodeCCJump, Source: fault.SourceCC, Severity: fault.SevWarning,
		Recovery: fault.RecoveredContinued, PID: p.PID, PIDKnown: true,
		PacketOffset: p.Offset, Ordinal: p.Ordinal,
		Span:   fault.Interval{Start: st.lastOrdinal, End: p.Ordinal + 1},
		Detail: fmt.Sprintf("jump: %s (cc %d after %d)", why, p.CC, st.last),
		Extra: map[string]string{
			"kind": "jump", "cc": fmt.Sprintf("%d", p.CC),
			"previous_cc": fmt.Sprintf("%d", st.last),
		},
	})
	st.last = p.CC
	st.dupStreak = 0
}

func (c *Continuity) emit(ev fault.Event) {
	c.events = append(c.events, ev)
	if c.opts.OnEvent != nil {
		c.opts.OnEvent(ev)
	}
}

// EmitNew appends every not-yet-emitted event to dst and clears the
// analyzer's own list, so checkpoints carry each event exactly once.
func (c *Continuity) EmitNew(dst []fault.Event) []fault.Event {
	dst = append(dst, c.events...)
	c.events = c.events[:0]
	return dst
}

// Observe inspects one packet. Packets that are not synchronized or have an
// undeterminable PID are skipped here; the scanner already recorded them.
func (c *Continuity) Observe(p Packet) {
	if !p.SyncOK || !p.Known {
		return
	}
	if p.PID == PIDNull {
		return
	}
	if p.HasAdapt && p.Discontinuity {
		c.stats.Discontinuities++
		c.perPID[p.PID] = &ccState{have: true, last: p.CC, lastOrdinal: p.Ordinal, lastOffset: p.Offset}
		c.emit(fault.Event{
			Code: fault.CodeCCDiscontinuity, Source: fault.SourceCC, Severity: fault.SevInfo,
			Recovery: fault.RecoveredResynced, PID: p.PID, PIDKnown: true,
			PacketOffset: p.Offset, Ordinal: p.Ordinal,
			Span:   fault.Interval{Start: p.Ordinal, End: p.Ordinal + 1},
			Detail: "discontinuity indicator resets continuity counter",
		})
		return
	}
	st, ok := c.perPID[p.PID]
	if !ok || !st.have {
		c.perPID[p.PID] = &ccState{have: true, last: p.CC, lastOrdinal: p.Ordinal, lastOffset: p.Offset}
		return
	}
	c.stats.PIDPackets++
	// A packet without payload must not advance the counter.
	if !p.HasPayload {
		if p.CC != st.last {
			// Payload-less packets repeat the previous counter by
			// definition; anything else is a real discontinuity.
			c.recordJump(p, st, "payload-less packet with changed counter")
		}
		st.lastOrdinal = p.Ordinal
		st.lastOffset = p.Offset
		return
	}
	fwd := (p.CC - st.last) & 0x0F
	switch {
	case fwd == 1:
		st.last = p.CC
		st.lastOrdinal = p.Ordinal
		st.lastOffset = p.Offset
		st.dupStreak = 0
		return
	case fwd == 0:
		st.dupStreak++
		c.stats.Duplicates++
		c.emit(fault.Event{
			Code: fault.CodeCCDuplicate, Source: fault.SourceCC, Severity: fault.SevInfo,
			Recovery: fault.RecoveredNone, PID: p.PID, PIDKnown: true,
			PacketOffset: p.Offset, Ordinal: p.Ordinal,
			Span: fault.Interval{Start: st.lastOrdinal, End: p.Ordinal + 1},
			Detail: fmt.Sprintf("continuity counter repeated (%d), duplicate streak %d",
				p.CC, st.dupStreak),
			Extra: map[string]string{
				"cc": fmt.Sprintf("%d", p.CC), "streak": fmt.Sprintf("%d", st.dupStreak),
				"previous_ordinal": fmt.Sprintf("%d", st.lastOrdinal),
			},
		})
		// Keep the same expectation: a duplicate does not consume a value.
		st.lastOrdinal = p.Ordinal
		st.lastOffset = p.Offset
		return
	}

	// fwd in 2..15. A small forward distance is a gap (contiguous values
	// lost); a large forward distance means the counter actually moved
	// backwards, which is a jump rather than a burst loss.
	missing := int(fwd) - 1
	backward := fwd > 8
	code := fault.CodeCCGap
	kind := "gap"
	if backward || missing == 1 {
		code = fault.CodeCCJump
		kind = "jump"
	}
	if code == fault.CodeCCGap {
		c.stats.Gaps++
		c.stats.GapPackets += uint64(missing)
	} else {
		c.stats.Jumps++
	}
	c.emit(fault.Event{
		Code: code, Source: fault.SourceCC, Severity: fault.SevWarning,
		Recovery: fault.RecoveredContinued, PID: p.PID, PIDKnown: true,
		PacketOffset: p.Offset, Ordinal: p.Ordinal,
		Span: fault.Interval{Start: st.lastOrdinal, End: p.Ordinal + 1},
		Detail: fmt.Sprintf("%s: cc %d after %d, %d value(s) unaccounted",
			kind, p.CC, st.last, missing),
		Extra: map[string]string{
			"kind": kind, "cc": fmt.Sprintf("%d", p.CC),
			"previous_cc":      fmt.Sprintf("%d", st.last),
			"missing":          fmt.Sprintf("%d", missing),
			"previous_ordinal": fmt.Sprintf("%d", st.lastOrdinal),
		},
	})
	st.last = p.CC
	st.lastOrdinal = p.Ordinal
	st.lastOffset = p.Offset
	st.dupStreak = 0
}
