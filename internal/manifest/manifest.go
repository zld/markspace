// Package manifest builds and verifies the release manifest: input
// digests, per-frame SHA-256, per-layer segment boundaries, audio
// normalization results, recovery positions and an overall digest.
package manifest

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"mediapack/internal/audio"
	"mediapack/internal/clock"
	"mediapack/internal/fanout"
	"mediapack/internal/model"
	"mediapack/internal/recovery"
	"mediapack/internal/render"
)

// FileName is the manifest file inside the output directory.
const FileName = "manifest.json"

// Input is one hashed input file.
type Input struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

// Manifest is the release manifest. Digest covers every other field, so
// identical inputs and processing always yield an identical digest.
type Manifest struct {
	Version     int                                  `json:"version"`
	Seed        uint64                               `json:"seed"`
	PixelFormat string                               `json:"pixelFormat"`
	Inputs      []Input                              `json:"inputs"`
	Frames      []render.FrameMeta                   `json:"frames"`
	Segments    map[string][]fanout.SegmentMeta      `json:"segments"`
	Audio       *audio.Report                        `json:"audio"`
	Recovery    map[string]recovery.LayerCheckpoint  `json:"recovery"`
	MaxAlignErr clock.AlignError                     `json:"maxAlignErr"`
	Digest      string                               `json:"digest"`
}

// ComputeDigest returns the SHA-256 of the canonical encoding of all
// fields except Digest itself.
func (m *Manifest) ComputeDigest() string {
	copy := *m
	copy.Digest = ""
	data, _ := json.Marshal(copy)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

// Finalize sets the digest field.
func (m *Manifest) Finalize() { m.Digest = m.ComputeDigest() }

// Write stores the manifest atomically.
func Write(dir string, m *Manifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, FileName)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return model.New(model.CodeIO, "manifest:write", -1, "write: %v", err)
	}
	return os.Rename(tmp, path)
}

// Read loads a manifest from dir.
func Read(dir string) (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		return nil, model.New(model.CodeIO, "manifest:read", -1, "read: %v", err)
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, model.New(model.CodeCorrupt, "manifest:read", -1, "parse: %v", err)
	}
	return &m, nil
}

// Verify cross-checks the manifest against the artifacts in dir and
// returns the list of differences found (empty means ok).
func Verify(dir string, m *Manifest) []string {
	var diffs []string
	bad := func(format string, args ...any) {
		diffs = append(diffs, fmt.Sprintf(format, args...))
	}
	for _, f := range m.Frames {
		path := filepath.Join(dir, "frames", render.Name(f.Seq))
		sum, err := render.HashFile(path)
		if err != nil {
			bad("frame %d: %v", f.Seq, err)
			continue
		}
		if sum != f.SHA256 {
			bad("frame %d: hash %s != manifest %s", f.Seq, sum, f.SHA256)
		}
	}
	for layer, segs := range m.Segments {
		for i, s := range segs {
			if i == 0 && s.FirstFrame != 0 {
				bad("layer %s: first segment starts at frame %d", layer, s.FirstFrame)
			}
			if i > 0 && s.FirstFrame != segs[i-1].LastFrame+1 {
				bad("layer %s: segment %d boundary %d after %d", layer, i, s.FirstFrame, segs[i-1].LastFrame)
			}
			if int(s.LastFrame) >= len(m.Frames) {
				bad("layer %s: segment %d frame %d outside %d frames", layer, i, s.LastFrame, len(m.Frames))
			}
			path := filepath.Join(dir, "segments", layer, fanout.SegmentName(s.Index))
			sum, err := render.HashFile(path)
			if err != nil {
				bad("layer %s segment %d: %v", layer, s.Index, err)
				continue
			}
			if sum != s.SHA256 {
				bad("layer %s segment %d: hash mismatch", layer, s.Index)
			}
		}
		cp, ok := m.Recovery[layer]
		if !ok {
			bad("layer %s: no recovery checkpoint", layer)
		} else if len(segs) > 0 {
			last := segs[len(segs)-1]
			if cp.LastSegment != int(last.Index) || cp.LastFrame != int(last.LastFrame) {
				bad("layer %s: checkpoint %+v vs last segment %d/%d", layer, cp, last.Index, last.LastFrame)
			}
		}
	}
	if m.Digest != m.ComputeDigest() {
		bad("manifest digest mismatch")
	}
	return diffs
}
