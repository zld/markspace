// Package manifest writes the deterministic output manifest that records what
// was produced for one asset, including the timeline checkpoints used to
// verify alignment.
package manifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/zld/rtx/internal/worker"
)

// Name is the manifest filename inside an asset directory.
const Name = "manifest.json"

// Version is the on-disk manifest schema version.
const Version = 1

// Checkpoint ties a manifest time to a source sample so a verifier can compare
// the declared timeline against the source with nanosecond precision.
type Checkpoint struct {
	Index    int    `json:"index"`
	PTS      int64  `json:"pts_ns"`
	RTPTS    uint32 `json:"rtp_ts"`
	Duration int64  `json:"duration_ns"`
}

// TrackManifest is the manifest portion for one track.
type TrackManifest struct {
	TrackID     uint32       `json:"track_id"`
	Timescale   uint32       `json:"timescale"`
	SSRC        uint32       `json:"ssrc"`
	ClockRate   uint32       `json:"clock_rate"`
	FirstRTPTS  uint32       `json:"first_rtp_ts"`
	LastRTPTS   uint32       `json:"last_rtp_ts"`
	Checkpoints []Checkpoint `json:"checkpoints"`
}

// Manifest is the full document written for one asset run.
type Manifest struct {
	Version    int                     `json:"version"`
	InputName  string                  `json:"input"`
	InputBytes int64                   `json:"input_bytes"`
	Content    string                  `json:"content_digest"`
	Container  string                  `json:"container_digest"`
	ParamsKey  string                  `json:"params_key"`
	TargetBPS  int64                   `json:"target_bps"`
	Tracks     []TrackManifest         `json:"tracks"`
	Artifacts  []worker.ArtifactDigest `json:"artifacts"`
}

// Build assembles a manifest from a worker result and digests.
func Build(inputName string, inputBytes int64, content, containerDigest, paramsKey string, targetBPS int64, res *worker.Result) *Manifest {
	m := &Manifest{
		Version:    Version,
		InputName:  filepath.Base(inputName),
		InputBytes: inputBytes,
		Content:    content,
		Container:  containerDigest,
		ParamsKey:  paramsKey,
		TargetBPS:  targetBPS,
		Artifacts:  res.Digests,
	}
	for _, t := range res.Tracks {
		tm := TrackManifest{TrackID: t.TrackID, Timescale: t.Timescale, SSRC: t.SSRC,
			ClockRate: t.ClockRate, FirstRTPTS: t.FirstRTPTS, LastRTPTS: t.LastRTPTS}
		for _, s := range t.Samples {
			tm.Checkpoints = append(tm.Checkpoints, Checkpoint{Index: s.Index, PTS: s.PTS,
				RTPTS: s.RTPTS, Duration: s.Duration})
		}
		m.Tracks = append(m.Tracks, tm)
	}
	return m
}

// Encode marshals the manifest deterministically (stable key order is
// guaranteed by struct field order; slices preserve their order).
func (m *Manifest) Encode() ([]byte, error) {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Write atomically writes the manifest into dir and returns its digest.
// The file is fsynced and renamed into place so a crash never leaves a
// partially written manifest that passes a presence check.
func Write(dir string, m *Manifest) (worker.ArtifactDigest, error) {
	data, err := m.Encode()
	if err != nil {
		return worker.ArtifactDigest{}, err
	}
	path := filepath.Join(dir, Name)
	tmp, err := os.CreateTemp(dir, ".manifest-*.tmp")
	if err != nil {
		return worker.ArtifactDigest{}, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return worker.ArtifactDigest{}, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return worker.ArtifactDigest{}, err
	}
	if err := tmp.Close(); err != nil {
		return worker.ArtifactDigest{}, err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return worker.ArtifactDigest{}, err
	}
	sum := sha256.Sum256(data)
	return worker.ArtifactDigest{Name: Name, Bytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}, nil
}

// Read loads and validates a manifest from dir.
func Read(dir string) (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, Name))
	if err != nil {
		return nil, err
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("manifest decode: %w", err)
	}
	if m.Version != Version {
		return nil, fmt.Errorf("manifest version %d unsupported", m.Version)
	}
	return &m, nil
}

// Digest returns the SHA-256 of the manifest's canonical encoding.
func (m *Manifest) Digest() (string, error) {
	data, err := m.Encode()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
