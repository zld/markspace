// Package ingest reads the project-defined MP4 and MXF metadata subsets,
// preserving every field's original value together with its source
// location (file + box/KLV path).
package ingest

// Field is a metadata value plus the location it was read from.
type Field[T any] struct {
	Value  T      `json:"value"`
	Source string `json:"source"` // e.g. "mp4:moov/trak[0]/tkhd.matrix"
}

// Crop is a pixel inset on each side of the coded frame.
type Crop struct {
	Top    uint32 `json:"top"`
	Left   uint32 `json:"left"`
	Bottom uint32 `json:"bottom"`
	Right  uint32 `json:"right"`
}

// Color status values. Conflicting sources are reported, never silently
// overwritten.
const (
	ColorResolved   = "resolved"
	ColorUnresolved = "unresolved"
)

// SampleTiming is one run of constant-delta samples (from stts or the MXF
// track descriptor).
type SampleTiming struct {
	Delta uint32 `json:"delta"` // in track timescale units
	Count uint32 `json:"count"`
}

// Track kinds.
const (
	KindVideo = "video"
	KindAudio = "audio"
)

// TrackMeta is the normalized metadata of one track, with provenance.
type TrackMeta struct {
	File       string `json:"file"`
	Format     string `json:"format"` // "mp4" | "mxf"
	TrackIndex int    `json:"trackIndex"`
	TrackID    uint32 `json:"trackID"`
	Kind       string `json:"kind"`
	Timescale  uint32 `json:"timescale"`

	Width  uint32 `json:"width,omitempty"`
	Height uint32 `json:"height,omitempty"`

	Rotation *Field[int32]  `json:"rotation,omitempty"`
	Crop     *Field[Crop]   `json:"crop,omitempty"`
	Color    []Field[string] `json:"color,omitempty"`
	ColorStatus string      `json:"colorStatus,omitempty"`

	Layout     *Field[string] `json:"layout,omitempty"`
	SampleRate *Field[uint32] `json:"sampleRate,omitempty"`

	Timing []SampleTiming `json:"timing,omitempty"` // video sample runs
}

// AddColor records a color value from a source. The first value wins;
// later sources that disagree flip the track to unresolved without
// discarding any value.
func (t *TrackMeta) AddColor(f Field[string]) {
	t.Color = append(t.Color, f)
	seen := map[string]bool{}
	for _, c := range t.Color {
		seen[c.Value] = true
	}
	if len(seen) > 1 {
		t.ColorStatus = ColorUnresolved
	} else {
		t.ColorStatus = ColorResolved
	}
}

// SampleCount returns the total number of timed samples.
func (t *TrackMeta) SampleCount() uint64 {
	var n uint64
	for _, r := range t.Timing {
		n += uint64(r.Count)
	}
	return n
}

// File is the parse result of one input container.
type File struct {
	Path   string       `json:"path"`
	Format string       `json:"format"`
	Tracks []*TrackMeta `json:"tracks"`
}
