// Package manifest parses a multi-bitrate publish manifest and compares its
// declared segment boundaries and keyframe positions against the media
// timeline parsed from fragmented MP4.
package manifest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"

	"regress/internal"
)

// Version is the manifest schema version understood by this package.
const Version = 1

// Kind distinguishes track kinds declared by the manifest.
type Kind string

const (
	KindVideo Kind = "video"
	KindAudio Kind = "audio"
)

// Color is the declared video color metadata.
type Color struct {
	Scheme    string `json:"scheme"`
	Primaries uint16 `json:"primaries"`
	Transfer  uint16 `json:"transfer"`
	Matrix    uint16 `json:"matrix"`
	FullRange bool   `json:"full_range"`
}

// Track declares one media track's timing and format parameters.
type Track struct {
	ID           string `json:"id"`
	MediaTrackID uint32 `json:"media_track_id"`
	Kind       Kind   `json:"kind"`
	Timescale  int64  `json:"timescale"`
	SampleRate int64  `json:"sample_rate,omitempty"`
	Channels   int    `json:"channels,omitempty"`
	Layout     string `json:"layout,omitempty"`
	Width      uint16 `json:"width,omitempty"`
	Height     uint16 `json:"height,omitempty"`
	Color      *Color `json:"color,omitempty"`
}

// Segment declares one publish segment's media-time extent.
type Segment struct {
	Index         int    `json:"index"`
	StartTicks    int64  `json:"start_ticks"`
	DurationTicks int64  `json:"duration_ticks"`
	Fragment      int    `json:"fragment"`
	Keyframe      bool   `json:"keyframe"`
}

// EndTicks returns the declared inclusive end of the segment.
func (s Segment) EndTicks() int64 { return s.StartTicks + s.DurationTicks }

// Representation is one quality level in the ladder.
type Representation struct {
	ID           string    `json:"id"`
	Track        string    `json:"track"`
	BandwidthBPS int64     `json:"bandwidth_bps"`
	Segments     []Segment `json:"segments"`
}

// Manifest is the parsed publish description.
type Manifest struct {
	Version        int              `json:"version"`
	Tracks         []Track          `json:"tracks"`
	Representations []Representation `json:"representations"`
}

// TrackID returns the declared track by id.
func (m *Manifest) TrackID(id string) (Track, bool) {
	for _, t := range m.Tracks {
		if t.ID == id {
			return t, true
		}
	}
	return Track{}, false
}

// Clock returns the track's rational clock rate.
func (t Track) Clock() (core.Rational, error) {
	return core.NewRational(t.Timescale, 1)
}

// Parse reads a manifest from raw bytes.
func Parse(raw []byte) (*Manifest, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, core.Wrap(core.CodeManifestInvalid, core.PhaseManifest, err, "decode manifest")
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, core.NewError(core.CodeManifestInvalid, core.PhaseManifest,
			"manifest has trailing data after the top-level object")
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// ParseFile reads and parses a manifest from a local file.
func ParseFile(path string) (*Manifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, core.Wrap(core.CodeIO, core.PhaseManifest, err, "read manifest %q", path)
	}
	return Parse(raw)
}

// Validate checks structure and timing invariants. Each violation is reported
// with the stable code that names it.
func (m *Manifest) Validate() error {
	if m.Version != Version {
		return core.NewError(core.CodeManifestInvalid, core.PhaseManifest,
			"manifest version %d is not supported (want %d)", m.Version, Version)
	}
	if len(m.Tracks) == 0 {
		return core.NewError(core.CodeManifestInvalid, core.PhaseManifest, "manifest declares no tracks")
	}
	seenTrack := make(map[string]bool)
	for i, t := range m.Tracks {
		if t.ID == "" {
			return core.NewError(core.CodeManifestInvalid, core.PhaseManifest, "track %d has no id", i)
		}
		if seenTrack[t.ID] {
			return core.NewError(core.CodeManifestInvalid, core.PhaseManifest, "duplicate track id %q", t.ID)
		}
		seenTrack[t.ID] = true
		if t.MediaTrackID == 0 {
			return core.NewError(core.CodeManifestInvalid, core.PhaseManifest,
				"track %q has no media track id", t.ID)
		}
		if _, err := t.Clock(); err != nil {
			return core.NewError(core.CodeTimebaseInvalid, core.PhaseManifest,
				"track %q has an invalid timescale %d", t.ID, t.Timescale)
		}
		switch t.Kind {
		case KindVideo:
			if t.Width == 0 || t.Height == 0 {
				return core.NewError(core.CodeManifestInvalid, core.PhaseManifest,
					"video track %q has no frame size", t.ID)
			}
		case KindAudio:
			if t.SampleRate <= 0 || t.Channels <= 0 {
				return core.NewError(core.CodeManifestInvalid, core.PhaseManifest,
					"audio track %q has invalid sample rate or channel count", t.ID)
			}
			if t.Layout == "" {
				return core.NewError(core.CodeManifestInvalid, core.PhaseManifest,
					"audio track %q has no channel layout", t.ID)
			}
		default:
			return core.NewError(core.CodeManifestInvalid, core.PhaseManifest,
				"track %q has unknown kind %q", t.ID, t.Kind)
		}
	}
	seenRep := make(map[string]bool)
	for _, r := range m.Representations {
		if r.ID == "" || seenRep[r.ID] {
			return core.NewError(core.CodeManifestInvalid, core.PhaseManifest,
				"representation id %q is empty or duplicated", r.ID)
		}
		seenRep[r.ID] = true
		if _, ok := m.TrackID(r.Track); !ok {
			return core.NewError(core.CodeManifestInvalid, core.PhaseManifest,
				"representation %q references unknown track %q", r.ID, r.Track)
		}
		if r.BandwidthBPS <= 0 {
			return core.NewError(core.CodeManifestInvalid, core.PhaseManifest,
				"representation %q has non-positive bandwidth %d", r.ID, r.BandwidthBPS)
		}
		if len(r.Segments) == 0 {
			return core.NewError(core.CodeManifestInvalid, core.PhaseManifest,
				"representation %q declares no segments", r.ID)
		}
		for i, s := range r.Segments {
			if s.DurationTicks < 0 {
				return core.NewError(core.CodeNegativeDuration, core.PhaseManifest,
					"representation %q segment %d has negative duration %d", r.ID, i, s.DurationTicks)
			}
			if s.StartTicks < 0 {
				return core.NewError(core.CodeManifestInvalid, core.PhaseManifest,
					"representation %q segment %d has negative start %d", r.ID, i, s.StartTicks)
			}
			if s.Fragment < 0 {
				return core.NewError(core.CodeSampleOutOfRange, core.PhaseManifest,
					"representation %q segment %d references fragment %d", r.ID, i, s.Fragment)
			}
			if i > 0 {
				prev := r.Segments[i-1]
				if s.StartTicks != prev.EndTicks() {
					return core.NewError(core.CodeManifestInvalid, core.PhaseManifest,
						"representation %q segment %d starts at %d, previous ends at %d",
						r.ID, i, s.StartTicks, prev.EndTicks())
				}
			}
		}
	}
	return nil
}

// SortedRepresentations returns the ladder ordered by track, then bandwidth
// descending, then id, so reports are stable.
func (m *Manifest) SortedRepresentations() []Representation {
	out := append([]Representation(nil), m.Representations...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Track != out[j].Track {
			return out[i].Track < out[j].Track
		}
		if out[i].BandwidthBPS != out[j].BandwidthBPS {
			return out[i].BandwidthBPS > out[j].BandwidthBPS
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// String renders a compact one-line description used in summaries.
func (r Representation) String() string {
	return fmt.Sprintf("%s/%s@%d", r.Track, r.ID, r.BandwidthBPS)
}
