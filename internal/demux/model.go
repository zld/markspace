// Package demux parses MP4/MOV containers and RTP capture files into a shared,
// offset-annotated in-memory model. Parsed samples keep their exact source byte
// ranges so every downstream item can be traced back to input bytes.
package demux

import "mediarc/internal/media"

// Sample is one timed media unit. Payload is the verbatim source bytes and
// SrcRange is the half-open byte interval they occupy in the input file.
type Sample struct {
	Index       uint32          // 0-based decode-order index within the track
	Duration    uint32          // duration in the track's media time scale
	Composition int64           // composition offset (cts-pts) in media ticks
	Sync        bool            // keyframe / random-access point
	Payload     []byte          // exact source bytes (never re-encoded)
	SrcRange    media.ByteRange // byte range inside the source container
}

// EditPoint is one normalized edit-list entry expressed in movie time scale.
// Media interval is half-open [MediaStart,MediaEnd); an empty media interval
// (empty edit) has MediaStart==MediaEnd.
type EditPoint struct {
	MovieStart int64 // half-open start, movie timescale
	MovieEnd   int64 // half-open end, movie timescale
	MediaStart int64 // media-time start, track timescale (-1 for empty edit)
	MediaEnd   int64 // media-time end, track timescale
	Empty      bool
}

// Transition marks a boundary between two edit segments. Samples whose media
// timestamp is strictly less than Boundary belong to the outgoing segment;
// ownership is fixed so re-runs classify identically.
type Transition struct {
	TrackID  uint32
	Boundary int64 // media-tick boundary, half-open
	Incoming bool  // true when the next segment starts here
}

// Track describes one container track plus its samples.
type Track struct {
	TrackID     uint32 // stable tkhd track ID
	Kind        media.Kind
	Handler     string // hdlr handler type, e.g. vide/soun
	Timescale   uint32 // mdhd timescale
	Duration    int64  // mdhd duration in media ticks
	Samples     []Sample
	Edits       []EditPoint
	Transitions []Transition
	// CodecConfig is the verbatim stsd sample-entry bytes, captured opaquely
	// so no codec-specific knowledge is required to preserve it.
	CodecType   string
	CodecConfig []byte
	// SrcRange covers the track's moov/trak box for error localization.
	SrcRange media.ByteRange
}

// Container is the parsed MP4/MOV file.
type Container struct {
	Path       string
	Brand      string
	MovieScale uint32 // mvhd timescale
	Duration   int64  // mvhd duration in movie ticks
	Tracks     []*Track
	// MdatRange covers the media data box.
	MdatRange media.ByteRange
	// Size is the total input length in bytes.
	Size int64
}

// SampleCount totals samples across all tracks.
func (c *Container) SampleCount() int {
	n := 0
	for _, tr := range c.Tracks {
		n += len(tr.Samples)
	}
	return n
}
