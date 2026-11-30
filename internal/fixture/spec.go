package fixture

import (
	"fmt"
	"math/rand"
)

// TrackSpec describes one video rendition or audio track used by the fixture
// generators.
type TrackSpec struct {
	ID        uint32
	Kind      string // "video" or "audio"
	Timescale uint32
	// FrameDur is the nominal duration of one sample in media timescale
	// units. For VFR video it is the base duration.
	FrameDur uint32
	// Frames is the sample count.
	Frames int
	// KeyEvery is the sync-sample interval in frames (1 means every frame).
	KeyEvery int
	// KeyOffset shifts the sync-sample phase, letting fixtures build two
	// renditions whose keyframes never coincide.
	KeyOffset int
	// Width and Height are only written for video.
	Width  uint16
	Height uint16
	// SampleSize is the number of payload bytes per sample.
	SampleSize uint32
	// CompositionDelay, when positive, adds a one-entry ctts so every
	// sample's presentation time follows its decode time by this many
	// media-timescale units. It exercises B-frame-style reorder handling.
	CompositionDelay uint32
}

// spec defaults and validation.

// validate normalises a spec, filling safe defaults.
func (s TrackSpec) validate() (TrackSpec, error) {
	if s.ID == 0 {
		return s, fmt.Errorf("fixture: track id must be non-zero")
	}
	if s.Kind != "video" && s.Kind != "audio" {
		return s, fmt.Errorf("fixture: unknown track kind %q", s.Kind)
	}
	if s.Timescale == 0 {
		return s, fmt.Errorf("fixture: track %d has zero timescale", s.ID)
	}
	if s.FrameDur == 0 {
		return s, fmt.Errorf("fixture: track %d has zero frame duration", s.ID)
	}
	if s.Frames <= 0 {
		return s, fmt.Errorf("fixture: track %d has no frames", s.ID)
	}
	if s.KeyEvery <= 0 {
		s.KeyEvery = 1
	}
	if s.SampleSize == 0 {
		s.SampleSize = 64
	}
	if s.Kind == "audio" {
		s.KeyEvery = 1
	}
	if s.Width == 0 && s.Kind == "video" {
		s.Width, s.Height = 320, 180
	}
	return s, nil
}

// handler returns the 4-byte handler type.
func (s TrackSpec) handler() []byte {
	if s.Kind == "video" {
		return []byte("vide")
	}
	return []byte("soun")
}

// keyframe reports whether frame i is a sync sample.
func (s TrackSpec) keyframe(i int) bool {
	return (i+s.KeyOffset)%s.KeyEvery == 0
}

// vfrDurations returns per-frame durations. A zero-length result means CFR.
// VFR alternates the base duration with base*3/2 to mimic a mixed cadence;
// the alternation is deterministic and independent of the random seed.
func vfrDurations(spec TrackSpec, vfr bool) []uint32 {
	out := make([]uint32, spec.Frames)
	for i := range out {
		if !vfr {
			out[i] = spec.FrameDur
			continue
		}
		if i%3 == 2 {
			out[i] = spec.FrameDur + spec.FrameDur/2
		} else {
			out[i] = spec.FrameDur
		}
	}
	return out
}

// samplePayload produces deterministic sample bytes.
func samplePayload(r *rand.Rand, size uint32) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(r.Intn(256))
	}
	return b
}
