// Package repair turns the reordered packet stream into a monotonic playback
// timeline. Every mapping segment records why it was opened (continuous
// origin, source switch, clock rewind) and the original event offset of the
// anchoring packet, so each repaired time can be traced back to the raw log.
package repair

import (
	"rtrepair/internal/clock"
	merrors "rtrepair/internal/errors"
	"rtrepair/internal/media"
	"rtrepair/internal/model"
)

// Config controls timeline construction.
type Config struct {
	// AACSamplesPerFrame is the fixed sample count of one AAC frame (1024
	// for AAC LC).
	AACSamplesPerFrame uint32
}

// DefaultConfig returns the standard configuration.
func DefaultConfig() Config { return Config{AACSamplesPerFrame: 1024} }

// segment is one contiguous RTP-timestamp -> playback-time mapping.
type segment struct {
	reason     merrors.Reason // empty for the initial continuous segment
	source     string
	offset     int64 // original event offset that opened the segment
	anchorRTP  uint32
	anchorPlay clock.Rat
	ticksSoFar int64 // RTP ticks accumulated from durations since the anchor
	rate       uint32
	codec      model.Codec
	anchored   bool // false until the first packet fixes the RTP anchor
}

type pendingBoundary struct {
	ordinal uint64
	b       model.Boundary
}

// Timeline consumes packets in extended-sequence order and emits repaired
// entries. It is not safe for concurrent use.
type Timeline struct {
	cfg      Config
	cursor   clock.Rat
	seg      *segment
	entries  []model.TimelineEntry
	bounds   []model.Boundary
	pending  []pendingBoundary
	gapTotal uint64
	gapSeen  bool
	order    int
}

// New constructs an empty timeline.
func New(cfg Config) *Timeline {
	return &Timeline{cfg: cfg}
}

// Boundary queues an explicit source-switch or clock-rewind boundary read
// from the event log. ordinal is the arrival order among all records.
func (t *Timeline) Boundary(kind merrors.Reason, source string, offset, ordinal int64) {
	t.pending = append(t.pending, pendingBoundary{
		ordinal: uint64(ordinal),
		b:       model.Boundary{Kind: kind, Offset: offset, Source: source},
	})
}

// AddGap records a finalized missing sequence number. Missing packets add no
// duration (no audio is synthesized) and suppress rewind detection on the
// next real packet, whose RTP timestamp legitimately jumped.
func (t *Timeline) AddGap(_ model.Gap) {
	t.gapTotal++
	t.gapSeen = true
}

// Packet maps one reordered packet onto the repaired timeline. ordinal is
// the packet's arrival order among all event-log records and extSeq its
// extended RTP sequence number.
func (t *Timeline) Packet(p *model.PacketRecord, ordinal, extSeq uint64) model.TimelineEntry {
	t.applyDueBoundaries(ordinal)

	duration := t.packetDuration(p)
	switch {
	case t.seg == nil:
		t.openSegment("", p, p.Offset, false)
	case !t.seg.anchored:
		// First packet after an explicit boundary: fix the RTP anchor on the
		// already recorded boundary segment without adding a second boundary.
		t.anchorSegment(p)
	case p.Source != t.seg.source:
		t.openSegment(merrors.ReasonSourceSwitch, p, p.Offset, true)
	case t.gapSeen:
		// A gap consumed time on the sender clock without a local packet;
		// re-anchor rather than misreading the jump as a rewind.
		t.openSegment(t.seg.reason, p, p.Offset, false)
		t.gapSeen = false
	case !t.rtpMatchesSegment(p, duration):
		t.openSegment(merrors.ReasonClockRewind, p, p.Offset, true)
	}

	entry := model.TimelineEntry{
		OrderIndex:     t.order,
		ExtendedSeq:    extSeq,
		Source:         p.Source,
		ClockRate:      p.ClockRate,
		Codec:          p.Codec,
		EventOffset:    p.Offset,
		EventLine:      p.Line,
		RTPTimestamp:   p.Header.Timestamp,
		PlayStart:      t.cursor,
		PlayDuration:   duration,
		BoundaryReason: t.seg.reason,
		GapBefore:      t.gapTotal,
		Payload:        append([]byte(nil), p.Payload...),
	}
	t.order++
	t.entries = append(t.entries, entry)

	// Advance the exact playback cursor and the segment's RTP tick accumulator.
	t.cursor = t.cursor.Add(duration)
	if ticks, ok := media.Ticks(duration, p.ClockRate); ok {
		t.seg.ticksSoFar += ticks
	}
	return entry
}

// Finish flushes boundaries that arrived after the final packet and returns
// the repaired entries in playback order.
func (t *Timeline) Finish() ([]model.TimelineEntry, []model.Boundary) {
	for _, pb := range t.pending {
		t.bounds = append(t.bounds, pb.b)
	}
	t.pending = nil
	return t.entries, t.bounds
}

// Entries returns the entries produced so far without ending the timeline.
func (t *Timeline) Entries() []model.TimelineEntry { return t.entries }

// Boundaries returns all boundaries recorded so far.
func (t *Timeline) Boundaries() []model.Boundary { return t.bounds }

// Duration returns the current repaired timeline length in exact seconds.
func (t *Timeline) Duration() clock.Rat { return t.cursor }

// Gaps returns the number of finalized missing sequence numbers.
func (t *Timeline) Gaps() uint64 { return t.gapTotal }

// applyDueBoundaries opens segments for explicit boundaries whose arrival
// precedes the packet currently being mapped.
func (t *Timeline) applyDueBoundaries(ordinal uint64) {
	kept := t.pending[:0]
	for _, pb := range t.pending {
		if pb.ordinal < ordinal {
			t.bounds = append(t.bounds, pb.b)
			if t.seg == nil || t.seg.reason != pb.b.Kind || t.seg.source != pb.b.Source || t.seg.offset != pb.b.Offset {
				t.openBoundarySegment(pb.b)
			}
		} else {
			kept = append(kept, pb)
		}
	}
	t.pending = kept
}

// openBoundarySegment starts a mapping segment at the current cursor without
// a packet; the next Packet() call anchors its RTP timestamp onto it.
func (t *Timeline) openBoundarySegment(b model.Boundary) {
	t.seg = &segment{
		reason:     b.Kind,
		source:     b.Source,
		offset:     b.Offset,
		anchorPlay: t.cursor,
	}
}

// anchorSegment fixes the RTP anchor of a boundary-opened segment on its
// first packet.
func (t *Timeline) anchorSegment(p *model.PacketRecord) {
	t.seg.anchorRTP = p.Header.Timestamp
	t.seg.rate = p.ClockRate
	t.seg.codec = p.Codec
	t.seg.source = p.Source
	t.seg.anchored = true
}

// openSegment starts a fresh mapping segment anchored on packet p. When
// record is true the discontinuity is appended to the boundary trace.
func (t *Timeline) openSegment(reason merrors.Reason, p *model.PacketRecord, offset int64, record bool) {
	if record {
		t.bounds = append(t.bounds, model.Boundary{Kind: reason, Offset: offset, Source: p.Source})
	}
	t.seg = &segment{
		reason:     reason,
		source:     p.Source,
		offset:     offset,
		anchorRTP:  p.Header.Timestamp,
		anchorPlay: t.cursor,
		rate:       p.ClockRate,
		codec:      p.Codec,
		anchored:   true,
	}
}

// rtpMatchesSegment verifies that the packet's RTP timestamp equals the value
// implied by the exact durations accumulated since the segment anchor.
func (t *Timeline) rtpMatchesSegment(p *model.PacketRecord, duration clock.Rat) bool {
	if p.ClockRate != t.seg.rate || p.Codec != t.seg.codec {
		return false
	}
	if _, ok := media.Ticks(duration, p.ClockRate); !ok {
		return false
	}
	// The sender clock must read anchor + ticks accumulated before this packet.
	expected := uint32(int64(t.seg.anchorRTP) + t.seg.ticksSoFar)
	return p.Header.Timestamp == expected
}

// packetDuration is the single call site that derives a packet's exact
// duration from its codec framing.
func (t *Timeline) packetDuration(p *model.PacketRecord) clock.Rat {
	switch p.Codec {
	case model.CodecOpus:
		if len(p.Payload) == 0 {
			// Empty payload: zero-length but still a real packet record.
			return clock.Zero()
		}
		return media.OpusPacketDuration(p.Payload[0])
	case model.CodecAAC:
		return media.AACFrameDuration(t.cfg.AACSamplesPerFrame, p.ClockRate)
	default:
		return clock.Zero()
	}
}
