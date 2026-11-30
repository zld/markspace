package model

// Media types use the canonical hdlr handler_type four-character codes.
const (
	MediaVideo = "vide"
	MediaAudio = "soun"
)

// Known codec identifiers (four-character-codes as strings).
const (
	CodecAVC1 = "avc1" // H.264
	CodecMP4V = "mp4v" // MPEG-4 visual
	CodecMP4A = "mp4a" // AAC / MPEG-4 audio
)

// Sample is one canonical, demuxed compressed sample. All timestamps are
// expressed in the owning track's timescale unless suffixed otherwise.
type Sample struct {
	// Index is the zero-based ordinal of the sample inside its track.
	Index int `json:"index"`
	// DTS is the decode timestamp in source track timescale ticks.
	DTS int64 `json:"dts"`
	// PTSOffset is the composition offset (PTS = DTS + PTSOffset); it may be
	// negative for B-frame style edit ordering.
	PTSOffset int64 `json:"pts_offset"`
	// Duration is the sample duration in source track timescale ticks.
	Duration uint64 `json:"duration"`
	// DataOffset is the absolute byte offset of the sample payload in the
	// source file.
	DataOffset int64 `json:"data_offset"`
	// Size is the compressed payload length in bytes.
	Size uint64 `json:"size"`
	// PayloadSHA256 is the hex SHA-256 of the compressed bytes.
	PayloadSHA256 string `json:"payload_sha256"`
	// IsSync marks random-access samples (stss entries); audio is always sync.
	IsSync bool `json:"is_sync"`
}

// CodecConfig holds the codec-specific configuration that must survive a
// remux. The raw bytes are the exact bytes found inside the stsd entry, so
// the remuxer can write them back without decoding anything.
type CodecConfig struct {
	Codec       string `json:"codec"`
	ConfigType  string `json:"config_type"` // "avcC" | "esds"
	ConfigBytes []byte `json:"config_bytes"`
	// RawEntry is the complete stsd sample-entry box (header included),
	// captured verbatim so a remux can write it back without decoding.
	RawEntry []byte `json:"-"`
	// Visual fields (zero for audio).
	Width  uint32 `json:"width,omitempty"`
	Height uint32 `json:"height,omitempty"`
	// Audio fields (zero for video).
	AudioChannels   uint16 `json:"audio_channels,omitempty"`
	AudioSampleRate uint32 `json:"audio_sample_rate,omitempty"`
}

// Track is the canonical representation of one source track.
type Track struct {
	// TrackID is the mp4 track_ID from tkhd.
	TrackID   uint32      `json:"track_id"`
	MediaType string      `json:"media_type"`
	Timescale uint32      `json:"timescale"`
	Codec     CodecConfig `json:"codec"`
	// HandlerName is copied from hdlr for diagnostics.
	HandlerName string   `json:"handler_name"`
	Samples     []Sample `json:"samples"`
	// SampleTableOffset records the stbl box offset for error reporting.
	SampleTableOffset int64 `json:"sample_table_offset,omitempty"`
}

// DurationTicks sums all sample durations in track timescale ticks.
func (t *Track) DurationTicks() uint64 {
	var total uint64
	for i := range t.Samples {
		total += t.Samples[i].Duration
	}
	return total
}

// SampleCount returns the number of samples.
func (t *Track) SampleCount() int { return len(t.Samples) }
