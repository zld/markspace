// Package model holds the value types shared across pipeline stages. Stages
// never redefine time or record identity; they pass these structs so that
// original offsets and mapping reasons survive end to end.
package model

import (
	"github.com/pion/rtp"

	"rtrepair/internal/clock"
	merrors "rtrepair/internal/errors"
)

// Codec identifies the payload codec of an RTP stream.
type Codec string

const (
	CodecOpus Codec = "opus"
	CodecAAC  Codec = "aac"
)

// EventKind discriminates the records read from an event log.
type EventKind string

const (
	// KindRTP is a packet record.
	KindRTP EventKind = "rtp"
	// KindSourceSwitch marks an explicit source change boundary.
	KindSourceSwitch EventKind = "src"
	// KindClockRewind marks an explicit clock discontinuity boundary.
	KindClockRewind EventKind = "rewind"
)

// PacketRecord is one RTP packet exactly as found in the event log.
// Offset is the byte offset of the record's first byte in the original file,
// retained on every derived structure for traceability.
type PacketRecord struct {
	Line      int
	Offset    int64
	Source    string
	ClockRate uint32
	Codec     Codec
	Header    rtp.Header
	Payload   []byte
	Raw       []byte
	// ExtSeq is the extended (48-bit) sequence number assigned by the
	// reorderer. It is zero before the packet passes through Reorderer.Push.
	ExtSeq uint64
	// ArrivalOrdinal is this packet's global position among all successfully
	// read event-log records, shared with boundary records for ordering.
	ArrivalOrdinal uint64
}

// Event is a single decoded event-log record.
type Event struct {
	Kind   EventKind
	Line   int
	Offset int64
	Source string
	Packet *PacketRecord // non-nil only for KindRTP
}

// Gap describes one sequence number that never arrived before its window
// closed. No audio is synthesized for it.
type Gap struct {
	ExtendedSeq uint64
	AtOffset    int64 // offset of the record that aged the gap out, -1 at EOF
}

// Boundary records a discontinuity in the repaired timeline.
type Boundary struct {
	Kind   merrors.Reason
	Offset int64
	Source string
}

// TimelineEntry is one packet's position on the repaired, monotonic timeline.
// All times are exact rationals; no stage rounds them.
type TimelineEntry struct {
	OrderIndex   int
	ExtendedSeq  uint64
	Source       string
	ClockRate    uint32
	Codec        Codec
	EventOffset  int64
	EventLine    int
	RTPTimestamp uint32
	PlayStart    clock.Rat
	PlayDuration clock.Rat
	// BoundaryReason is empty for a continuous mapping, otherwise the reason
	// of the boundary that opened this mapping segment.
	BoundaryReason merrors.Reason
	// GapBefore counts missing sequence numbers finalized before this entry.
	GapBefore uint64
	Payload   []byte
	// MP4MoofOffset is the aligned media-trace moof byte offset, -1 if the
	// entry has no valid MP4 sample behind it.
	MP4MoofOffset int64
	// Keyframe reports whether the aligned MP4 sample is a sync sample.
	Keyframe bool
}
