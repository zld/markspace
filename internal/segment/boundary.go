// Package segment cuts a parsed stream into segments at keyframe boundaries
// and proves that the exported RTP packets reconstruct each segment exactly.
//
// Two invariants keep packs from misaligning downstream:
//
//   - a segment starts on a keyframe unit boundary, so every segment is
//     independently decodable, and
//   - packet boundaries never fall inside an Annex B start code or an OBU
//     header, so a receiver can resynchronise at any packet.
//
// Nothing is ever synthesised: a segment whose bytes are missing is reported
// out of range rather than padded.
package segment

import (
	"crypto/sha256"
	"fmt"

	"github.com/pion/rtp"

	"media-check/internal/clock"
	"media-check/internal/codec"
	"media-check/internal/fault"
	"media-check/internal/index"
)

// Options controls segmentation and RTP export.
type Options struct {
	MTU         int
	StartSeq    uint16
	StartTime   uint32
	SSRC        uint32
	PayloadType uint8
	MaxSegments int
}

// DefaultOptions apply when zero.
var DefaultOptions = Options{
	MTU: 1200, StartSeq: 1000, StartTime: 1000, SSRC: 0x4d434b31,
	PayloadType: 96, MaxSegments: 1 << 16,
}

func (o Options) normalized() Options {
	if o.MTU <= 0 {
		o.MTU = DefaultOptions.MTU
	}
	if o.MaxSegments <= 0 {
		o.MaxSegments = DefaultOptions.MaxSegments
	}
	if o.StartSeq == 0 && o.StartTime == 0 && o.SSRC == 0 && o.PayloadType == 0 {
		o.StartSeq = DefaultOptions.StartSeq
		o.StartTime = DefaultOptions.StartTime
		o.SSRC = DefaultOptions.SSRC
		o.PayloadType = DefaultOptions.PayloadType
	}
	return o
}

// Packet is one exported RTP packet: a byte range inside its segment.
type Packet struct {
	Sequence  uint16
	Offset    int64 // relative to the segment start
	Size      int
	Timestamp uint32
	Marker    bool
	// hash of the exact payload bytes
	Hash [32]byte
}

// Segment is a decodable run of units starting at a keyframe.
type Segment struct {
	Index     int
	FirstUnit int
	LastUnit  int
	Offset    int64 // absolute byte offset in the stream
	Size      int64
	Keyframe  bool
	Timestamp clock.Ticks
	Duration  clock.Ticks
	SHA256    [32]byte
	Packets   []Packet
}

// End returns the exclusive end offset.
func (s Segment) End() int64 { return s.Offset + s.Size }

// BuildSegments splits the stream at indexed keyframes. Timestamps are left at
// zero until AssignTiming runs.
func BuildSegments(st *codec.Stream, ix index.Index, opts Options) ([]Segment, error) {
	opts = opts.normalized()
	if len(ix.Entries) == 0 {
		return nil, fault.New(fault.CodeSegmentEmpty, 0, "index has no keyframes to cut on")
	}
	if len(ix.Entries) > opts.MaxSegments {
		return nil, fault.New(fault.CodeSegmentOversize, 0,
			"%d segments exceed limit %d", len(ix.Entries), opts.MaxSegments)
	}
	var segs []Segment
	for i, e := range ix.Entries {
		startUnit := int(e.UnitIndex)
		if startUnit < 0 || startUnit >= len(st.Units) {
			return nil, fault.New(fault.CodeIndexOutOfRange, int64(index.HeaderSize+i*index.RecordSize),
				"keyframe %d names unit %d of %d", i, startUnit, len(st.Units))
		}
		seg := Segment{
			Index: i, FirstUnit: startUnit, LastUnit: len(st.Units) - 1,
			Offset: st.Units[startUnit].Offset, Keyframe: true,
		}
		if i+1 < len(ix.Entries) {
			next := int(ix.Entries[i+1].UnitIndex)
			if next <= startUnit || next > len(st.Units) {
				return nil, fault.New(fault.CodeSegmentOutOfRange,
					int64(index.HeaderSize+(i+1)*index.RecordSize),
					"keyframe %d unit %d does not follow %d", i+1, next, startUnit)
			}
			seg.LastUnit = next - 1
		}
		seg.Size = st.Units[seg.LastUnit].End() - seg.Offset
		if seg.Size <= 0 || seg.End() > st.Size {
			return nil, fault.New(fault.CodeSegmentOutOfRange, seg.Offset,
				"segment %d range [%d,%d) outside stream size %d", i, seg.Offset, seg.End(), st.Size)
		}
		segs = append(segs, seg)
	}
	return segs, nil
}

// AssignTiming sets each segment's timestamp from the track sample that starts
// it and derives durations from the following segment. End is the stream's
// end tick and bounds the final segment's duration. It fails if a segment
// has no starting timestamp, because undated segments cannot be placed.
func AssignTiming(segs []Segment, stamps map[int]clock.Ticks, end clock.Ticks) error {
	for i := range segs {
		ts, ok := stamps[segs[i].FirstUnit]
		if !ok {
			return fault.New(fault.CodeSegmentOutOfRange, segs[i].Offset,
				"segment %d starting at unit %d has no timestamp", i, segs[i].FirstUnit)
		}
		if i > 0 && ts < segs[i-1].Timestamp {
			return fault.New(fault.CodeTrackTimeRegression, segs[i].Offset,
				"segment %d timestamp %d precedes %d", i, ts, segs[i-1].Timestamp)
		}
		segs[i].Timestamp = ts
	}
	for i := range segs {
		var next clock.Ticks
		if i+1 < len(segs) {
			next = segs[i+1].Timestamp
		} else {
			next = end
		}
		if next < segs[i].Timestamp {
			return fault.New(fault.CodeTrackTimeRegression, segs[i].Offset,
				"segment %d end %d precedes start %d", i, next, segs[i].Timestamp)
		}
		segs[i].Duration = next - segs[i].Timestamp
	}
	return nil
}

// Hash fills SHA256 for each segment from the raw stream bytes and returns the
// segment hashes in order.
func HashSegments(segs []Segment, data []byte) error {
	for i := range segs {
		s := &segs[i]
		if s.Offset < 0 || s.End() > int64(len(data)) {
			return fault.New(fault.CodeSegmentOutOfRange, s.Offset,
				"segment %d range [%d,%d) outside data of %d bytes", s.Index, s.Offset, s.End(), len(data))
		}
		s.SHA256 = sha256.Sum256(data[s.Offset:s.End()])
	}
	return nil
}

// ExportRTP packetises each segment, assigns contiguous sequence numbers and
// returns the packets. Packet boundaries are chosen at unit boundaries where
// possible and never inside a unit header.
func ExportRTP(segs []Segment, st *codec.Stream, data []byte, opts Options) error {
	opts = opts.normalized()
	seq := opts.StartSeq
	for i := range segs {
		s := &segs[i]
		if s.End() > int64(len(data)) {
			return fault.New(fault.CodeSegmentOutOfRange, s.Offset,
				"segment %d beyond data", s.Index)
		}
		s.Packets = s.Packets[:0]
		ts := opts.StartTime + uint32(s.Timestamp)
		pos := s.Offset
		unitIdx := s.FirstUnit
		for pos < s.End() {
			unit := findUnit(st, unitIdx, pos)
			limit := s.End()
			if limit-pos > int64(opts.MTU) {
				limit = pos + int64(opts.MTU)
			}
			// Never end in the middle of a unit header.
			if unit != nil {
				hdrEnd := unit.Offset + unit.HeaderSize
				if pos < hdrEnd && limit < hdrEnd {
					limit = hdrEnd
				}
			}
			size := int(limit - pos)
			if size <= 0 {
				return fault.New(fault.CodeSegmentRTPBoundary, pos,
					"segment %d produced a non-positive packet", s.Index)
			}
			pkt := Packet{Sequence: seq, Offset: pos - s.Offset, Size: size, Timestamp: ts}
			pkt.Hash = sha256.Sum256(data[pos:limit])
			s.Packets = append(s.Packets, pkt)
			seq++
			pos = limit
			for unitIdx < len(st.Units) && st.Units[unitIdx].End() <= pos {
				unitIdx++
			}
		}
		if len(s.Packets) > 0 {
			s.Packets[len(s.Packets)-1].Marker = true
		}
	}
	return nil
}

func findUnit(st *codec.Stream, start int, pos int64) *codec.Unit {
	for i := start; i < len(st.Units); i++ {
		u := &st.Units[i]
		if pos >= u.Offset && pos < u.End() {
			return u
		}
		if u.Offset > pos {
			return nil
		}
	}
	return nil
}

// ValidateRTP re-parses the wire packets of a segment and proves that:
//
//   - sequence numbers are contiguous (wrapping is allowed, gaps are not),
//   - payloads concatenate to exactly the segment bytes (nothing missing,
//     nothing invented),
//   - no packet boundary falls inside a unit header,
//   - the marker bit is set on exactly the last packet.
func ValidateRTP(s Segment, st *codec.Stream, data []byte, opts Options) error {
	opts = opts.normalized()
	if len(s.Packets) == 0 {
		return fault.New(fault.CodeSegmentEmpty, s.Offset, "segment %d has no packets", s.Index)
	}
	var rebuilt []byte
	var wire rtp.Packet
	prevSeq := s.Packets[0].Sequence
	for i, p := range s.Packets {
		start := s.Offset + p.Offset
		if p.Offset < 0 || start < s.Offset || start+int64(p.Size) > s.End() {
			return fault.New(fault.CodeSegmentRTPBoundary, start,
				"packet %d range escapes segment %d", i, s.Index)
		}
		payload := data[start : start+int64(p.Size)]
		if sha256.Sum256(payload) != p.Hash {
			return fault.New(fault.CodeSegmentRTPBoundary, start,
				"packet %d payload hash changed", i)
		}
		wire = rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				PayloadType:    opts.PayloadType,
				SequenceNumber: p.Sequence,
				Timestamp:      p.Timestamp,
				SSRC:           opts.SSRC,
				Marker:         p.Marker,
			},
			Payload: append([]byte(nil), payload...),
		}
		raw, err := wire.Marshal()
		if err != nil {
			return fault.Wrap(fault.CodeSegmentRTPBoundary, start, err, "marshal packet %d", i)
		}
		var back rtp.Packet
		if err := back.Unmarshal(raw); err != nil {
			return fault.Wrap(fault.CodeSegmentRTPBoundary, start, err, "unmarshal packet %d", i)
		}
		if i > 0 {
			want := prevSeq + 1
			if back.SequenceNumber != want {
				return fault.New(fault.CodeSegmentRTPSequence, start,
					"packet %d sequence %d, want %d", i, back.SequenceNumber, want)
			}
		}
		prevSeq = back.SequenceNumber
		if i == len(s.Packets)-1 && !back.Marker {
			return fault.New(fault.CodeSegmentRTPBoundary, start, "last packet lacks marker bit")
		}
		if i != len(s.Packets)-1 && back.Marker {
			return fault.New(fault.CodeSegmentRTPBoundary, start, "packet %d has spurious marker", i)
		}
		if err := checkBoundary(st, s, start, start+int64(p.Size)); err != nil {
			return err
		}
		rebuilt = append(rebuilt, back.Payload...)
	}
	if int64(len(rebuilt)) != s.Size {
		return fault.New(fault.CodeSegmentRTPBoundary, s.Offset,
			"segment %d rebuilt %d of %d bytes", s.Index, len(rebuilt), s.Size)
	}
	orig := data[s.Offset:s.End()]
	sumRebuilt := sha256.Sum256(rebuilt)
	sumOrig := sha256.Sum256(orig)
	if sumRebuilt != sumOrig {
		return fault.New(fault.CodeSegmentRTPBoundary, s.Offset,
			"segment %d rebuilt bytes differ from source", s.Index)
	}
	return nil
}

func checkBoundary(st *codec.Stream, s Segment, start, end int64) error {
	for _, u := range st.Units[s.FirstUnit : s.LastUnit+1] {
		hdrEnd := u.Offset + u.HeaderSize
		if start > u.Offset && start < hdrEnd {
			return fault.New(fault.CodeSegmentRTPBoundary, start,
				"packet starts inside the header of unit %d [%d,%d)", u.Index, u.Offset, hdrEnd)
		}
		if end > u.Offset && end < hdrEnd {
			return fault.New(fault.CodeSegmentRTPBoundary, end,
				"packet ends inside the header of unit %d [%d,%d)", u.Index, u.Offset, hdrEnd)
		}
	}
	return nil
}

// Summary renders a segment for terminal output.
func (s Segment) Summary() string {
	return fmt.Sprintf("segment=%d units=%d..%d range=[%d,%d) bytes=%d sha256=%x packets=%d",
		s.Index, s.FirstUnit, s.LastUnit, s.Offset, s.End(), s.Size, s.SHA256, len(s.Packets))
}
