// Package index identifies media assets by content instead of path. Four
// independent digests are tracked: raw source bytes, MP4 box structure, the
// track mapping and the processing parameters. A same-path replacement or a
// re-mux therefore changes at least one digest, while an unchanged rerun
// keeps every digest stable.
package index

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"relayctl/internal/scan"
	"relayctl/internal/timeline"
)

// Digest is a lowercase hex SHA-256 value.
type Digest string

// SourceDigest hashes the exact source bytes. Any content replacement, even
// one that preserves length, changes this digest.
func SourceDigest(data []byte) Digest {
	sum := sha256.Sum256(data)
	return Digest(hex.EncodeToString(sum[:]))
}

// boxRow is one canonical line of the box digest. Offsets and sizes are
// included so moved or resized boxes matter; payload bytes are deliberately
// excluded because mdat content is covered by SourceDigest.
type boxRow struct {
	Type   string `json:"t"`
	Offset int64  `json:"o"`
	Size   int64  `json:"s"`
	Depth  int    `json:"d"`
}

// BoxDigest hashes the structural summary of a scanned MP4. A re-mux that
// only rewrites mdat payload leaves this unchanged; any box layout change
// alters it.
func BoxDigest(tree *scan.Tree) Digest {
	rows := make([]boxRow, 0)
	for _, n := range tree.Flatten() {
		rows = append(rows, boxRow{Type: n.Type, Offset: n.Offset, Size: n.Size, Depth: n.Depth})
	}
	h := sha256.New()
	enc := json.NewEncoder(h)
	_ = enc.Encode(rows)
	_ = enc.Encode(tree.Brands)
	return Digest(hex.EncodeToString(h.Sum(nil)))
}

// TrackMapping is the canonical identity of a timeline's tracks.
type TrackMapping struct {
	TrackID    uint16 `json:"track_id"`
	SSRC       uint32 `json:"ssrc"`
	RateNum    uint64 `json:"rate_num"`
	RateDen    uint64 `json:"rate_den"`
	ClipCount  int    `json:"clip_count"`
	FirstTick  uint32 `json:"first_tick"`
	LastEnd    uint32 `json:"last_end_tick"`
}

// TrackDigest hashes the track mapping derived from a parsed timeline.
func TrackDigest(tl *timeline.Timeline) Digest {
	maps := make([]TrackMapping, 0, len(tl.Tracks))
	for _, tr := range tl.Tracks {
		m := TrackMapping{
			TrackID: tr.ID, SSRC: tr.SSRC,
			RateNum: tr.Rate.Num, RateDen: tr.Rate.Den,
			ClipCount: len(tr.Clips),
		}
		if len(tr.Clips) > 0 {
			m.FirstTick = tr.Clips[0].StartTick
			m.LastEnd = tr.Clips[len(tr.Clips)-1].EndTick
		}
		maps = append(maps, m)
	}
	return canonicalDigest(maps)
}

// ParamsDigest hashes the processing parameters that affect an output asset.
// Map keys are sorted by the canonical encoder so parameter order never
// perturbs the result.
func ParamsDigest(params map[string]string) Digest {
	return canonicalDigest(params)
}

// Fingerprint is the combined identity of one indexed input.
type Fingerprint struct {
	Path     string `json:"path"`
	Source   Digest `json:"source"`
	Box      Digest `json:"box"`
	Track    Digest `json:"track"`
	Params   Digest `json:"params"`
}

// AssetKey folds the four digests into one stable task/asset identity.
func (f Fingerprint) AssetKey() string {
	h := sha256.New()
	for _, d := range []Digest{f.Source, f.Box, f.Track, f.Params} {
		h.Write([]byte(d))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// canonicalDigest serializes any JSON-able value with stable field ordering.
func canonicalDigest(v any) Digest {
	raw, err := json.Marshal(v)
	if err != nil {
		// All supported inputs are plain maps/structs; a failure here is a
		// programming error rather than bad user data.
		panic(err)
	}
	sum := sha256.Sum256(raw)
	return Digest(hex.EncodeToString(sum[:]))
}
