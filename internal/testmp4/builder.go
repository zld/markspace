// Package testmp4 builds minimal but valid MP4 files with raw box
// serialization. It exists so unit tests can produce deterministic
// fixtures (including deliberately corrupted ones) without invoking
// FFmpeg. The writer supports one or two tracks with the exact sample
// tables the probe module understands: stco/stsz/stsc/stts.
package testmp4

import (
	"encoding/binary"
	"errors"
)

// TrackSpec describes one track to generate.
type TrackSpec struct {
	Timescale uint32
	Handler   string // "vide" or "soun"
	// Deltas are per-sample durations in the track timescale.
	Deltas []uint32
	// Sample payload sizes; len must match len(Deltas).
	Sizes []uint32
}

// Builder accumulates a single fragmented-free MP4 file.
type Builder struct {
	tracks          []TrackSpec
	metadataPayload []byte
}

// New returns an empty builder.
func New() *Builder { return &Builder{} }

// AddTrack appends a track specification.
func (b *Builder) AddTrack(spec TrackSpec) error {
	if len(spec.Deltas) != len(spec.Sizes) {
		return errors.New("testmp4: deltas and sizes length mismatch")
	}
	if spec.Timescale == 0 {
		return errors.New("testmp4: timescale must be non-zero")
	}
	b.tracks = append(b.tracks, spec)
	return nil
}

// SetFreeformMetadata stores opaque bytes emitted in a udta/meta box.
func (b *Builder) SetFreeformMetadata(p []byte) { b.metadataPayload = p }

// box wraps a body with an 8-byte size/type header.
func box(typ string, body []byte) []byte {
	out := make([]byte, 8+len(body))
	binary.BigEndian.PutUint32(out, uint32(len(out)))
	copy(out[4:8], typ)
	copy(out[8:], body)
	return out
}

// fullHeader returns a version/flags prefix.
func fullHeader(version byte, flags uint32) []byte {
	h := make([]byte, 4)
	h[0] = version
	binary.BigEndian.PutUint32(h, flags)
	h[0] = version
	return h
}

type trackPlan struct {
	spec      TrackSpec
	chunkSize uint32
	duration  uint64
	// offsetPatchAt is the byte position inside moov where the chunk
	// offset uint32 must be written once mdat placement is known.
	offsetPatchAt int
}

// Build serializes the complete file. The returned slice is independent
// of the builder and may be truncated freely by callers.
func (b *Builder) Build() ([]byte, error) {
	if len(b.tracks) == 0 {
		return nil, errors.New("testmp4: at least one track required")
	}
	plans := make([]trackPlan, len(b.tracks))
	for i, t := range b.tracks {
		var chunkSize uint32
		var duration uint64
		for j := range t.Sizes {
			chunkSize += t.Sizes[j]
			duration += uint64(t.Deltas[j])
		}
		plans[i] = trackPlan{spec: t, chunkSize: chunkSize, duration: duration}
	}

	ftyp := buildFtyp()
	moov, err := b.buildMoov(plans)
	if err != nil {
		return nil, err
	}

	mdatHeaderLen := 8
	mdatStart := len(ftyp) + len(moov)
	chunkOffset := uint32(mdatStart + mdatHeaderLen)
	// offsetPatchAt is relative to the moov body; the serialized moov
	// carries an additional 8-byte box header.
	for i := range plans {
		binary.BigEndian.PutUint32(moov[8+plans[i].offsetPatchAt:], chunkOffset)
		chunkOffset += plans[i].chunkSize
	}

	var mdatBody []byte
	for _, p := range plans {
		buf := make([]byte, p.chunkSize)
		for k := range buf {
			buf[k] = byte(k*31 + len(p.spec.Handler)*7)
		}
		mdatBody = append(mdatBody, buf...)
	}
	mdat := box("mdat", mdatBody)

	out := make([]byte, 0, len(ftyp)+len(moov)+len(mdat))
	out = append(out, ftyp...)
	out = append(out, moov...)
	out = append(out, mdat...)
	return out, nil
}

func buildFtyp() []byte {
	body := make([]byte, 8+4*2)
	copy(body[0:4], "isom")
	binary.BigEndian.PutUint32(body[4:8], 0x200)
	copy(body[8:12], "isom")
	copy(body[12:16], "mp41")
	return box("ftyp", body)
}
