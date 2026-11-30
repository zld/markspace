package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash"
	"io"
)

// Hard safety limits. The kernel refuses input beyond these bounds instead of
// trusting container-declared sizes.
const (
	MaxFileSize   int64 = 512 << 20 // 512 MiB
	MaxBoxSize    int64 = MaxFileSize
	MaxBoxDepth         = 16
	MaxTracks           = 32
	MaxSamples          = 1_000_000
	MaxSampleSize int64 = 64 << 20 // 64 MiB
	CopyBufSize         = 64 << 10 // 64 KiB bounded streaming buffer
)

// TrackSummary is the immutable per-track fingerprint inside a SourceSummary.
type TrackSummary struct {
	TrackID   uint32 `json:"track_id"`
	MediaType string `json:"media_type"`
	Codec     string `json:"codec"`
	Timescale uint32 `json:"timescale"`
	Samples   int    `json:"samples"`
	// Digest covers every sample descriptor (timestamps, offsets, sizes and
	// per-sample payload hashes), so any source change invalidates the key.
	Digest string `json:"digest"`
}

// SourceSummary is the read-only fingerprint of an input asset.
type SourceSummary struct {
	FileSHA256 string         `json:"file_sha256"`
	Size       int64          `json:"size"`
	Tracks     []TrackSummary `json:"tracks"`
}

// HashFile streams the file through SHA-256 with a bounded buffer and returns
// the hex digest and the number of bytes read. Files larger than MaxFileSize
// are rejected with CodeFileTooLarge.
func HashFile(r io.Reader) (string, int64, error) {
	h := sha256.New()
	n, err := io.CopyBuffer(h, io.LimitReader(r, MaxFileSize+1), make([]byte, CopyBufSize))
	if err != nil {
		return "", 0, NewFault(CodeIO, StageRead, 0, "hashing source: %v", err)
	}
	if n > MaxFileSize {
		return "", 0, NewFault(CodeFileTooLarge, StageRead, n,
			"source exceeds limit %d bytes", MaxFileSize)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// hashCanonical JSON-marshals v with deterministic field order and feeds the
// bytes (plus a domain tag) into h.
func hashCanonical(h hash.Hash, domain string, v any) {
	h.Write([]byte(domain))
	b, err := json.Marshal(v)
	if err != nil {
		// All our hashed types are plain structs/slices of primitives.
		panic("model: cannot marshal canonical hash input: " + err.Error())
	}
	h.Write(b)
}

// BuildTrackDigest returns a stable hex digest covering the track identity and
// every sample descriptor including per-sample payload hashes.
func BuildTrackDigest(t *Track) string {
	h := sha256.New()
	type sampleDesc struct {
		Index         int    `json:"i"`
		DTS           int64  `json:"dts"`
		PTSOffset     int64  `json:"pto"`
		Duration      uint64 `json:"dur"`
		DataOffset    int64  `json:"off"`
		Size          uint64 `json:"sz"`
		PayloadSHA256 string `json:"sha"`
		IsSync        bool   `json:"sync"`
	}
	descs := make([]sampleDesc, len(t.Samples))
	for i, s := range t.Samples {
		descs[i] = sampleDesc{s.Index, s.DTS, s.PTSOffset, s.Duration,
			s.DataOffset, s.Size, s.PayloadSHA256, s.IsSync}
	}
	head := struct {
		TrackID   uint32 `json:"track_id"`
		MediaType string `json:"media_type"`
		Codec     string `json:"codec"`
		Timescale uint32 `json:"timescale"`
	}{t.TrackID, t.MediaType, t.Codec.Codec, t.Timescale}
	hashCanonical(h, "track-head:", head)
	hashCanonical(h, "track-samples:", descs)
	return hex.EncodeToString(h.Sum(nil))
}

// BuildSourceSummary assembles the immutable summary from the file digest and
// the demuxed tracks.
func BuildSourceSummary(fileSHA string, size int64, tracks []*Track) SourceSummary {
	sum := SourceSummary{FileSHA256: fileSHA, Size: size, Tracks: make([]TrackSummary, 0, len(tracks))}
	for _, t := range tracks {
		sum.Tracks = append(sum.Tracks, TrackSummary{
			TrackID:   t.TrackID,
			MediaType: t.MediaType,
			Codec:     t.Codec.Codec,
			Timescale: t.Timescale,
			Samples:   len(t.Samples),
			Digest:    BuildTrackDigest(t),
		})
	}
	return sum
}

// DerivedKey is the content-addressed identity of a remux product. It is
// determined solely by the source digest, the explicit mapping rules and the
// output configuration — never by file paths or timestamps — so identical
// inputs always produce the identical key and changing one input invalidates
// only the affected derivative.
func DerivedKey(src SourceSummary, mapping any, outputConfig any) string {
	h := sha256.New()
	h.Write([]byte("mediakernel/derived/v1\n"))
	hashCanonical(h, "source:", src)
	hashCanonical(h, "mapping:", mapping)
	hashCanonical(h, "output:", outputConfig)
	return hex.EncodeToString(h.Sum(nil))
}
