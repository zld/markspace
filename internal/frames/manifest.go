// Package frames defines the frame manifest: per-frame metadata, content
// digests and fragment boundaries, plus constraint validation against the
// source MP4 file.
package frames

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"

	"rtpregress/internal/clock"
	"rtpregress/internal/fault"
)

// StageParse is the pipeline stage that owns manifest validation.
const StageParse = "parse"

// FrameMeta describes one image frame and its raw extent in the source file.
type FrameMeta struct {
	Index     uint32   `json:"index"`
	Ticks     uint64   `json:"ticks"`      // timestamp in the shared timebase
	Offset    int64    `json:"offset"`     // first byte in the source MP4
	Length    uint32   `json:"length"`     // byte length in the source MP4
	SHA256    string   `json:"sha256"`     // hex digest of the frame bytes
	FragSizes []uint32 `json:"frag_sizes"` // RTP fragment boundaries
}

// Manifest is the validated frame list of one source.
type Manifest struct {
	Source   string         `json:"source"`
	TrackID  uint32         `json:"track_id"`
	Timebase clock.Timebase `json:"timebase"`
	Frames   []FrameMeta    `json:"frames"`
}

// Load reads and validates a manifest JSON file. fileSize is the size of the
// source MP4 the manifest describes.
func Load(path string, fileSize int64) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fault.New(fault.CodeInternal, StageParse, path, -1, "read manifest: %v", err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fault.New(fault.CodeManifest, StageParse, path, 0, "parse manifest: %v", err)
	}
	if err := m.Validate(fileSize); err != nil {
		return nil, err
	}
	return &m, nil
}

// Validate checks timebase, offsets, lengths, digests, monotonic timestamps
// and fragment boundaries. The first violation is reported with the frame's
// raw offset.
func (m *Manifest) Validate(fileSize int64) error {
	if err := m.Timebase.Validate(StageParse, m.Source); err != nil {
		return err
	}
	if len(m.Frames) == 0 {
		return fault.New(fault.CodeManifest, StageParse, m.Source, 0, "manifest has no frames")
	}
	var prevTicks uint64
	for i, f := range m.Frames {
		if uint32(i) != f.Index {
			return fault.New(fault.CodeManifest, StageParse, m.Source, f.Offset,
				"frame %d out of order at position %d", f.Index, i)
		}
		if f.Offset < 0 || f.Length == 0 || f.Offset+int64(f.Length) > fileSize {
			return fault.New(fault.CodeManifest, StageParse, m.Source, f.Offset,
				"frame %d spans [%d,%d) beyond source size %d",
				f.Index, f.Offset, f.Offset+int64(f.Length), fileSize).
				WithRange(f.Offset, f.Offset+int64(f.Length))
		}
		if len(f.SHA256) != 64 {
			return fault.New(fault.CodeManifest, StageParse, m.Source, f.Offset,
				"frame %d has malformed sha256 %q", f.Index, f.SHA256)
		}
		if _, err := hex.DecodeString(f.SHA256); err != nil {
			return fault.New(fault.CodeManifest, StageParse, m.Source, f.Offset,
				"frame %d has non-hex sha256 %q", f.Index, f.SHA256)
		}
		if i > 0 && f.Ticks <= prevTicks {
			return fault.New(fault.CodeManifest, StageParse, m.Source, f.Offset,
				"frame %d ticks %d not after previous %d", f.Index, f.Ticks, prevTicks)
		}
		prevTicks = f.Ticks
		if err := validateFrags(m.Source, f); err != nil {
			return err
		}
	}
	return nil
}

// validateFrags checks that fragment boundaries tile the frame exactly.
func validateFrags(source string, f FrameMeta) error {
	if len(f.FragSizes) == 0 {
		return fault.New(fault.CodeFragment, StageParse, source, f.Offset,
			"frame %d declares no fragments", f.Index)
	}
	var sum uint64
	for j, s := range f.FragSizes {
		if s == 0 {
			return fault.New(fault.CodeFragment, StageParse, source, f.Offset,
				"frame %d fragment %d has zero length", f.Index, j)
		}
		sum += uint64(s)
	}
	if sum != uint64(f.Length) {
		return fault.New(fault.CodeFragment, StageParse, source, f.Offset,
			"frame %d fragments sum to %d, length is %d", f.Index, sum, f.Length).
			WithRange(f.Offset, f.Offset+int64(f.Length))
	}
	return nil
}

// Digest returns the canonical content digest of the manifest, used for
// cache keys and checkpoint input digests.
func (m *Manifest) Digest() (string, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("marshal manifest: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// DigestOfBytes hashes raw frame bytes for comparison with FrameMeta.SHA256.
func DigestOfBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
