// Package timeline converts per-segment RTP media clocks onto one unified
// nanosecond timeline, enforces an ordering watermark and supports
// deterministic replay from checkpoints.
package timeline

import (
	"math"

	"github.com/pion/rtp"

	"mediasync/model"
)

// Unit is the unified timeline unit: nanoseconds since job start.
type Unit int64

// Nanoseconds returns the unified time in nanoseconds.
func (u Unit) Nanoseconds() int64 { return int64(u) }

// ClockConfig parameterizes the RTP->unified clock conversion.
type ClockConfig struct {
	// ClockRate is the RTP clock rate in Hz (e.g. 48000 for audio).
	ClockRate uint32
	// SegmentIndex is the 0-based position of the owning segment.
	SegmentIndex int
	// SegmentSource is the file name used in error annotations.
	SegmentSource string
	// MaxJump is the largest acceptable raw RTP step (in clock ticks)
	// before a discontinuity is declared.
	MaxJump uint32
	// WrapSpan is the modular span of the RTP timestamp. Standard RTP
	// timestamps are 32-bit; tests may use 16-bit spans.
	WrapSpan uint64
}

// PacketEvent is one RTP packet mapped onto the unified timeline.
type PacketEvent struct {
	Sequence     uint16 // raw RTP sequence number (preserved)
	RawTimestamp uint32 // raw RTP timestamp (preserved)
	ExtendedTS   uint64 // wrap-expanded timestamp in clock ticks
	Unified      Unit   // unified timeline position (ns)
	DriftPPM     int64  // estimated sender clock drift vs unified clock
	SegmentIndex int
	SampleIndex  int64
}

// Clock converts RTP packets of one or more segments into PacketEvents.
// Raw timestamps and sequence numbers are always retained; wrap expansion is
// applied only after continuity has been proven.
type Clock struct {
	cfg ClockConfig

	started      bool
	lastSeq      uint16
	lastRawTS    uint32
	lastExtended uint64
	unifiedBase  Unit // unified position corresponding to ExtendedTS==extBase
	extBase      uint64
	seqCycles    uint64 // unwrapped sequence cycles (for ordering)
	lastExtSeq   uint64
	driftPPM     int64
	nominalStep  uint64 // first observed forward tick step (reference rate)
}

// NewClock creates a Clock. A zero WrapSpan defaults to 2^32.
func NewClock(cfg ClockConfig) *Clock {
	if cfg.WrapSpan == 0 {
		cfg.WrapSpan = 1 << 32
	}
	if cfg.MaxJump == 0 {
		cfg.MaxJump = uint32(cfg.WrapSpan / 2)
	}
	return &Clock{cfg: cfg}
}

// unwrap expands a modular value against the previous expanded value. It
// returns the expanded value and whether a modular wrap (forward crossing of
// the span boundary) occurred. A small forward modular step always yields a
// positive expanded delta, including across the boundary; only a genuinely
// backwards or implausibly large step produces a negative/large delta.
func unwrap(prev, raw uint64, span uint64) (uint64, bool) {
	half := span / 2
	modDelta := (raw - (prev % span)) % span
	if modDelta > half {
		// Raw value lies in the previous cycle: true backwards movement.
		return prev - (span - modDelta), false
	}
	wrapped := prev%span+modDelta >= span
	return prev + modDelta, wrapped
}

// ticksToNS converts an amount of clock ticks to whole nanoseconds.
func ticksToNS(ticks uint64, rate uint32) int64 {
	if rate == 0 {
		return 0
	}
	return int64(math.Round(float64(ticks) * 1e9 / float64(rate)))
}

// Process maps one parsed RTP packet onto the unified timeline. The first
// packet anchors the clock; subsequent packets must prove continuity before
// any wrap is expanded.
func (c *Clock) Process(pkt *rtp.Packet, sampleIdx int64) (*PacketEvent, error) {
	if !c.started {
		c.started = true
		c.lastSeq = pkt.SequenceNumber
		c.lastRawTS = pkt.Timestamp
		c.lastExtended = uint64(pkt.Timestamp)
		c.extBase = c.lastExtended
		c.lastExtSeq = uint64(pkt.SequenceNumber)
		return c.emit(pkt, c.lastExtended, sampleIdx), nil
	}

	// Sequence continuity: 16-bit modular, always expandable (small modulus).
	extSeq, seqWrapped := unwrap(c.lastExtSeq, uint64(pkt.SequenceNumber), 1<<16)
	if seqWrapped {
		c.seqCycles++
	}

	// Expand the timestamp. With the corrected modular unwrap, a legitimate
	// rollover produces a small positive delta; a true discontinuity produces
	// a backwards delta or one larger than MaxJump in either direction.
	extended, tsWrapped := unwrap(c.lastExtended, uint64(pkt.Timestamp), c.cfg.WrapSpan)
	rawStep := int64(extended - c.lastExtended)
	step := rawStep
	if step < 0 {
		step = -step
	}
	if uint32(step) > c.cfg.MaxJump {
		cat := model.CatDiscontinuity
		if tsWrapped {
			cat = model.CatTimestampWrap
		}
		return nil, model.NewError(cat, c.cfg.SegmentSource,
			"RTP timestamp step exceeds continuity bound").
			AtSample(sampleIdx)
	}
	// A modular wrap must still advance the expanded clock. A backwards
	// expanded delta means continuity was never established.
	if tsWrapped && rawStep <= 0 {
		return nil, model.NewError(model.CatTimestampWrap, c.cfg.SegmentSource,
			"timestamp wrap observed without forward continuity").
			AtSample(sampleIdx)
	}

	// Drift estimate: compare the current inter-packet tick step against the
	// nominal step observed at stream start, expressed in parts per million.
	if c.nominalStep > 0 && step > 0 {
		c.driftPPM = (step - int64(c.nominalStep)) * 1_000_000 / int64(c.nominalStep)
	} else if step > 0 {
		c.nominalStep = uint64(step)
	}

	c.lastSeq = pkt.SequenceNumber
	c.lastRawTS = pkt.Timestamp
	c.lastExtended = extended
	c.lastExtSeq = extSeq
	return c.emit(pkt, extended, sampleIdx), nil
}

func (c *Clock) emit(pkt *rtp.Packet, extended uint64, sampleIdx int64) *PacketEvent {
	rel := extended - c.extBase
	return &PacketEvent{
		Sequence:     pkt.SequenceNumber,
		RawTimestamp: pkt.Timestamp,
		ExtendedTS:   extended,
		Unified:      c.unifiedBase + Unit(ticksToNS(rel, c.cfg.ClockRate)),
		DriftPPM:     c.driftPPM,
		SegmentIndex: c.cfg.SegmentIndex,
		SampleIndex:  sampleIdx,
	}
}

// SetBase anchors this clock at an explicit unified timeline position and
// expanded timestamp, used when chaining the clock across segments.
func (c *Clock) SetBase(unified Unit, extended uint64) {
	c.unifiedBase = unified
	c.extBase = extended
	if c.started {
		c.lastExtended = extended
	}
}

// DriftPPM returns the latest sender clock drift estimate.
func (c *Clock) DriftPPM() int64 { return c.driftPPM }

// CfgSegment updates the owning segment index and source annotation while the
// same clock is chained across multiple segments.
func (c *Clock) CfgSegment(index int, source string) {
	c.cfg.SegmentIndex = index
	c.cfg.SegmentSource = source
}
