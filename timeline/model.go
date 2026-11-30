package timeline

// Track kinds recognized by the supported subset.
const (
	KindVideo    = "video"
	KindAudio    = "audio"
	KindSubtitle = "subtitle"
	KindChapter  = "chapter"
	KindID3      = "id3"
	KindEmsg     = "emsg"
	KindSEI      = "sei"
)

// RawSample is one encoded frame or audio block with its native timing.
// Keyframe marks samples that may start a fragment.
type RawSample struct {
	Index      int
	Keyframe   bool
	RawOffset  int64 // byte offset of the sample payload in its source
	Payload    []byte
	Duration   Ticks // duration in the track's native time base
	DecodeTime Ticks // native-track decode time
	CommonTime Ticks // same instant on the 90 kHz common clock
}

// TimedEvent is a piece of timed metadata (subtitle cue, chapter, ID3, emsg,
// SEI). Native timing is preserved alongside the common-clock conversion.
type TimedEvent struct {
	Kind       string
	ID         string
	RawOffset  int64 // source byte offset of the event
	StartTime  Ticks // native time base of the event's target track
	EndTime    Ticks // native time base; zero for point events
	CommonTime Ticks // start instant on the common clock
	CommonEnd  Ticks // end instant on the common clock
	Payload    []byte
	InBounds   bool // set by validate; out-of-bounds events stay out of manifests
}

// MediaFragment is one parsed MP4 movie fragment for one rendition.
type MediaFragment struct {
	Index       int
	Track       string
	Kind        string
	FileOffset  int64 // offset of the fragment file within its source stream
	BaseDecode  Ticks // tfdt baseMediaDecodeTime, native time base
	CommonStart Ticks // first sample instant on the common clock
	CommonEnd   Ticks // end of the last sample on the common clock
	Samples     []RawSample
	Events      []TimedEvent // emsg boxes carried inside the fragment
}

// Rendition is one parsed bitrate: its fragments and timed metadata.
type Rendition struct {
	ID       string
	Kind     string // primary media kind, usually video
	Width    int
	Height   int
	TimeBase Rate
	Segments []*MediaFragment
	Events   []TimedEvent // subtitles, chapters, ID3, SEI targeting this rendition
}

// PacketGap is a contiguous run of missing RTP sequence numbers.
type PacketGap struct {
	Track      string
	FirstSeq   uint16
	LastSeq    uint16
	Count      int
	ByteOffset int64 // source offset where the gap was detected
}

// ReorderedPacket is an RTP packet after window reorder/dedup processing.
type ReorderedPacket struct {
	SSRC          uint32
	Sequence      uint16
	UnwrappedSeq  int64
	Timestamp     uint32
	UnwrappedTime int64
	Marker        bool
	PayloadType   uint8
	Payload       []byte
	ByteOffset    int64
	Duplicate     bool
	// CorrectedTime is the drift-corrected instant on the common clock,
	// populated by the transform stage.
	CorrectedTime int64
	// SampleIndex maps the packet to its access unit via sequence arithmetic.
	SampleIndex int
}

// Correction records one drift correction: the same instant before and after
// adjustment, plus the applied delta in common-clock ticks.
type Correction struct {
	Track       string
	AnchorIndex int
	Before      Ticks
	After       Ticks
	DeltaTicks  int64
}

// Stats holds deterministic off-line media measurements.
type Stats struct {
	FrameHash     string  // sha256 over ordered frame payloads
	SegmentHash   string  // sha256 over fragment payloads
	PixelMean     float64 // mean pixel value, must stay within 0..255
	AudioPeakDBFS float64 // peak amplitude in dBFS, must be <= 0
}
