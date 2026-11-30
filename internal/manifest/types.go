// Package manifest parses local HLS playlists and DASH MPDs into a single
// in-memory model that preserves segment order, durations, representations
// and source locations. It never partially succeeds: any malformed input
// produces a locatable error and no playlist.
package manifest

import (
	"archive-lab/internal/media"
)

// Kind identifies the manifest container format.
type Kind string

const (
	KindHLS  Kind = "hls"
	KindDASH Kind = "dash"
)

// Segment is one media part in playlist order.
type Segment struct {
	Seq           int            `json:"seq"`
	URI           string         `json:"uri"`
	InitURI       string         `json:"init_uri,omitempty"`
	DurationNanos int64          `json:"duration_nanos"`
	Timescale     uint32         `json:"timescale"`
	RawDuration   int64          `json:"raw_duration"`
	Loc           media.Location `json:"loc"`
}

// Representation is one DASH adaptation set entry or one HLS variant/rendition.
type Representation struct {
	ID            string         `json:"id"`
	Codecs        string         `json:"codecs,omitempty"`
	MIMEType      string         `json:"mime_type,omitempty"`
	BandwidthBps  int64          `json:"bandwidth_bps,omitempty"`
	Timescale     uint32         `json:"timescale"`
	MediaSequence uint64         `json:"media_sequence,omitempty"`
	Segments      []Segment      `json:"segments"`
	InitURI       string         `json:"init_uri,omitempty"`
	Loc           media.Location `json:"loc"`
}

// Playlist is the normalized output of both parsers.
type Playlist struct {
	Kind            Kind              `json:"kind"`
	Path            string            `json:"path"`
	TargetDuration  int64             `json:"target_duration_nanos,omitempty"`
	Independent     bool              `json:"independent_segments,omitempty"`
	Representations []*Representation `json:"representations"`
	// Source files that the manifest references relative to its directory.
	// Includes nested playlists reached from a master playlist.
	ReferencedFiles []string `json:"referenced_files,omitempty"`
}

// AllSegments flattens every representation's segments in storage order.
func (p *Playlist) AllSegments() []Segment {
	var out []Segment
	for _, r := range p.Representations {
		out = append(out, r.Segments...)
	}
	return out
}
