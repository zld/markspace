package ingest

// Source identifies which container a metadata value came from.
type Source string

const (
	SourceMXF Source = "mxf"
	SourceMP4 Source = "mp4"
)

// Transform is a rotation description. Degrees is the normalized value in the
// unified coordinate space (0/90/180/270); Raw preserves the original encoding.
type Transform struct {
	Source  Source `json:"source"`
	Raw     int32  `json:"raw"`     // e.g. MP4 matrix angle or MXF code
	Degrees int32  `json:"degrees"` // normalized
}

// CropRect is a crop description in the source's native pixel coordinates.
// Normalized values share one coordinate space (width x height, origin 0,0).
type CropRect struct {
	Source Source   `json:"source"`
	Raw    [4]int32 `json:"raw"` // source-native: MP4 clean-aperture fractions or MXF rect
	X      int32    `json:"x"`
	Y      int32    `json:"y"`
	Width  int32    `json:"width"`
	Height int32    `json:"height"`
}

// ColorDesc preserves one container's color description. When MXF and MP4
// disagree both are retained and a policy must pick the source.
type ColorDesc struct {
	Source    Source `json:"source"`
	Primaries uint16 `json:"primaries"`
	Transfer  uint16 `json:"transfer"`
	Matrix    uint16 `json:"matrix"`
	FullRange bool   `json:"full_range"`
}

// MediaItem is one timeline item parsed from MXF or MP4, with source offsets.
type MediaItem struct {
	ItemID        int32  `json:"item_id"`
	Source        Source `json:"source"`
	Offset        int64  `json:"offset"` // byte offset of the record in its file
	Tick          int64  `json:"tick"`   // raw time in the track's own clock
	DurationTicks int64  `json:"duration_ticks"`
	InputBytes    int64  `json:"input_bytes"`
}

// TrackMeta is the merged per-track metadata carried alongside the items.
type TrackMeta struct {
	Timescale  uint32      `json:"timescale"`
	EpochTick  int64       `json:"epoch_tick"`
	Width      int32       `json:"width"`
	Height     int32       `json:"height"`
	Transforms []Transform `json:"transforms"`
	Crops      []CropRect  `json:"crops"`
	Colors     []ColorDesc `json:"colors"`
}

// RTPSeqBase is the sequence-number base in the generated captures: packet
// for item n carries sequence RTPSeqBase+n, so item 1 starts at seq 101.
const RTPSeqBase = 100

// EventRecord is one client event, already split out of the EVT1 log stream.
type EventRecord struct {
	Offset    int64  `json:"offset"`
	Seq       uint32 `json:"seq"`
	ItemID    int32  `json:"item_id"`
	EventTick int64  `json:"event_tick"` // milliseconds on the event clock
	Kind      uint8  `json:"kind"`
}

// RTPRecord is one parsed RTP packet plus its file offset and sequence index.
type RTPRecord struct {
	Offset int64  `json:"offset"`
	Index  int    `json:"index"` // arrival order in the file
	Seq    uint16 `json:"seq"`
	TS     uint32 `json:"rtp_timestamp"`
	SSRC   uint32 `json:"ssrc"`
	Bytes  int    `json:"bytes"`
}
