package ingest

import (
	"encoding/binary"
	"sort"

	"github.com/pion/rtp"

	"streamcheck/timeline"
)

// RTPSource is one length-prefixed RTP byte stream.
type RTPSource struct {
	Track    string
	TimeBase timeline.Rate // RTP clock rate, e.g. 90000/1
	Data     []byte
	// Window is the reorder window in sequence-number space. Packets arriving
	// within it are reordered; missing sequences beyond it become gap records.
	Window int
}

// RTPResult holds the reordered packets, duplicates and contiguous gaps.
type RTPResult struct {
	Packets []timeline.ReorderedPacket
	Gaps    []timeline.PacketGap
	Dupes   int
}

// frameCursor reads one length-prefixed RTP packet, returning the packet bytes
// and the absolute source offset of its length prefix.
type frameCursor struct {
	data   []byte
	pos    int
	offset int64
}

func (c *frameCursor) next() (pkt []byte, off int64, ok bool) {
	if c.pos+4 > len(c.data) {
		return nil, 0, false
	}
	n := int(binary.BigEndian.Uint32(c.data[c.pos:]))
	start := c.pos + 4
	if n <= 0 || start+n > len(c.data) {
		return nil, int64(c.pos), false
	}
	pkt = c.data[start : start+n]
	off = int64(c.pos)
	c.pos = start + n
	c.offset = int64(c.pos)
	return pkt, off, true
}

// ParseRTP parses an RTP stream with three guarantees: duplicate sequence
// numbers are dropped, in-window disorder is reordered, and out-of-window
// losses become contiguous gap records without invented media.
func ParseRTP(src RTPSource, bag *timeline.ErrorBag) RTPResult {
	res := RTPResult{}
	cur := &frameCursor{data: src.Data}
	seqUnwrap, _ := timeline.NewUnwrapper(16)
	tsUnwrap, _ := timeline.NewUnwrapper(32)
	seen := map[uint16]bool{}
	var buffered map[uint16]timeline.ReorderedPacket
	if buffered == nil {
		buffered = map[uint16]timeline.ReorderedPacket{}
	}
	var nextExpected int64 // unwrapped sequence expected for in-order emit
	haveBase := false

	flushThrough := func(limit int64) {
		for {
			p, ok := buffered[uint16(nextExpected&0xffff)]
			if !ok {
				return
			}
			// Only accept when the buffered key really denotes nextExpected:
			// map keys are modular, so verify the unwrapped sequence.
			if p.UnwrappedSeq != nextExpected {
				return
			}
			res.Packets = append(res.Packets, p)
			delete(buffered, uint16(nextExpected&0xffff))
			nextExpected++
			_ = limit
		}
	}

	for {
		raw, off, ok := cur.next()
		if !ok {
			break
		}
		var pkt rtp.Packet
		if err := pkt.Unmarshal(raw); err != nil {
			bag.Add(timeline.NewError(src.Track, timeline.StageParse, "rtp", off, true,
				"malformed RTP packet: %v", err))
			continue
		}
		seq := pkt.Header.SequenceNumber
		if seen[seq] {
			res.Dupes++
			bag.Add(timeline.NewError(src.Track, timeline.StageParse, "rtp", off, true,
				"duplicate RTP sequence %d dropped", seq))
			continue
		}
		seen[seq] = true
		uSeq, err := seqUnwrap.Next(uint64(seq), src.Track, off)
		if err != nil {
			bag.Add(err.(*timeline.MediaError))
			continue
		}
		uTS, err := tsUnwrap.Next(uint64(pkt.Header.Timestamp), src.Track, off)
		if err != nil {
			bag.Add(err.(*timeline.MediaError))
			continue
		}
		rec := timeline.ReorderedPacket{
			SSRC: pkt.Header.SSRC, Sequence: seq, UnwrappedSeq: uSeq,
			Timestamp: pkt.Header.Timestamp, UnwrappedTime: uTS,
			Marker: pkt.Header.Marker, PayloadType: pkt.Header.PayloadType,
			Payload: append([]byte(nil), pkt.Payload...), ByteOffset: off,
		}
		if !haveBase {
			haveBase = true
			nextExpected = uSeq
			buffered[seq] = rec
			flushThrough(nextExpected)
			continue
		}
		// Out-of-window late/old packet: record as gap-adjacent loss, no media
		// is synthesized.
		if uSeq < nextExpected {
			bag.Add(timeline.NewError(src.Track, timeline.StageParse, "rtp", off, true,
				"packet seq %d arrived outside the reorder window", seq))
			continue
		}
		buffered[seq] = rec
		// Anything more than Window sequences ahead means the intervening
		// sequences are abandoned: close a gap record and advance the base.
		if uSeq-nextExpected >= int64(src.Window) {
			closeGap(&res, src.Track, nextExpected, uSeq, off)
			nextExpected = uSeq
		}
		flushThrough(uSeq)
	}

	// Drain remaining buffered packets in unwrapped order.
	remaining := make([]timeline.ReorderedPacket, 0, len(buffered))
	for _, p := range buffered {
		remaining = append(remaining, p)
	}
	sort.Slice(remaining, func(i, j int) bool { return remaining[i].UnwrappedSeq < remaining[j].UnwrappedSeq })
	if len(remaining) > 0 {
		if haveBase && remaining[0].UnwrappedSeq > nextExpected {
			closeGap(&res, src.Track, nextExpected, remaining[0].UnwrappedSeq, remaining[0].ByteOffset)
		}
		res.Packets = append(res.Packets, remaining...)
	}
	return res
}

// closeGap appends one contiguous gap record covering [want, got).
func closeGap(res *RTPResult, track string, want, got int64, offset int64) {
	if got <= want {
		return
	}
	count := int(got - want)
	res.Gaps = append(res.Gaps, timeline.PacketGap{
		Track:      track,
		FirstSeq:   uint16(want & 0xffff),
		LastSeq:    uint16((got - 1) & 0xffff),
		Count:      count,
		ByteOffset: offset,
	})
}
