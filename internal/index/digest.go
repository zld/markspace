// Package index builds content and encapsulation digests for media assets
// and persists an incremental dependency graph in embedded SQLite. The
// task pipeline consults the store to reuse unchanged assets and to
// invalidate exactly the assets affected by a changed segment, manifest or
// processing parameter.
package index

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
)

// Digest is a lowercase hex SHA-256 content identity.
type Digest string

// Hex returns the digest as a 64-character lowercase hex string.
func (d Digest) Hex() string { return string(d) }

// SHA256Bytes hashes raw bytes.
func SHA256Bytes(data []byte) Digest {
	sum := sha256.Sum256(data)
	return Digest(hex.EncodeToString(sum[:]))
}

// SHA256String hashes a canonical string (used for task keys and merged
// playlists).
func SHA256String(s string) Digest {
	sum := sha256.Sum256([]byte(s))
	return Digest(hex.EncodeToString(sum[:]))
}

// ContentDigest identifies media content change: it hashes the actual
// segment bytes. Re-encoded or retransmitted bytes with identical content
// produce the same digest.
func ContentDigest(segmentBytes []byte) Digest {
	return SHA256Bytes(segmentBytes)
}

// EncapsulationProfile captures the manifest/encapsulation-relevant facts
// about a segment, independent of payload bytes. It is the input to the
// encapsulation digest.
type EncapsulationProfile struct {
	Kind           string `json:"kind"`
	Timescale      uint32 `json:"timescale"`
	SampleCount    int    `json:"sample_count"`
	SampleDuration int64  `json:"sample_duration_nanos"`
	TotalDuration  int64  `json:"total_duration_nanos"`
	ByteRange      string `json:"byte_range,omitempty"`
	Discontinuity  bool   `json:"discontinuity,omitempty"`
	ManifestSHA    string `json:"manifest_sha"`
}

// EncapsulationDigest identifies manifest/encapsulation change: box layout,
// timescale, sample timing or byte-range changes alter it even when the
// payload bytes are untouched.
func EncapsulationDigest(p EncapsulationProfile) Digest {
	data, err := json.Marshal(p)
	if err != nil {
		panic(err) // all fields are trivially marshallable
	}
	return SHA256Bytes(data)
}

// ParamSignature is the canonical, stable representation of processing
// parameters. Keys are sorted so map iteration order cannot perturb the
// signature. Only strings, numbers and booleans are supported.
type ParamSignature map[string]any

// Canonical renders parameters as deterministic JSON.
func (p ParamSignature) Canonical() string {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ordered := make([][2]any, 0, len(keys))
	for _, k := range keys {
		ordered = append(ordered, [2]any{k, p[k]})
	}
	data, _ := json.Marshal(ordered)
	return string(data)
}

// ProcessorVersion is bumped whenever a stage implementation changes its
// output semantics, forcing recomputation of dependent assets.
const ProcessorVersion = "mediad-1.0.0"

// TaskKey derives the stable task identity from the input digest, the
// canonical parameter signature and the processor version. Re-running the
// same logical work always yields the same key.
func TaskKey(inputDigest Digest, params ParamSignature) Digest {
	composite := struct {
		Input     string `json:"input"`
		Params    string `json:"params"`
		Processor string `json:"processor"`
	}{inputDigest.Hex(), params.Canonical(), ProcessorVersion}
	data, _ := json.Marshal(composite)
	return SHA256Bytes(data)
}

// AssetKinds enumerate the indexed asset classes. The dependency edges
// decide which assets a change is allowed to invalidate.
const (
	KindSegmentMedia = "segment_media"
	KindSegmentEnc   = "segment_encapsulation"
	KindManifest     = "manifest"
	KindPlaylist     = "merged_playlist"
	KindMetrics      = "metrics"
)
