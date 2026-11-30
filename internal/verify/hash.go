// Package verify computes and compares content hashes: whole files,
// per-segment media ranges and the aggregate digest of a checklist.
package verify

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"sort"

	"medialab/internal/clock"
	"medialab/internal/manifest"
	"medialab/internal/mp4"
)

// HashBytes returns the hex SHA-256 of data.
func HashBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// HashFile returns the hex SHA-256 of a file's contents.
func HashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", clock.Wrap(0, 0, clock.StageVerify, "hash_file", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", clock.Wrap(0, 0, clock.StageVerify, "hash_file", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// SegmentResult is the outcome of one segment comparison.
type SegmentResult struct {
	TrackID uint32
	Name    string
	Want    string
	Got     string
	Match   bool
	Err     error
}

// SegmentSamples selects the samples covered by a segment window, expressed
// in track ticks on the decode clock.
func SegmentSamples(samples []mp4.Sample, start, duration int64) ([]mp4.Sample, error) {
	if duration < 0 {
		return nil, fmt.Errorf("segment duration %d is negative", duration)
	}
	end, err := clock.AddInt64(start, duration)
	if err != nil {
		return nil, err
	}
	var out []mp4.Sample
	for _, s := range samples {
		if s.DTS < start {
			continue
		}
		if s.DTS >= end {
			break
		}
		out = append(out, s)
	}
	return out, nil
}

// HashSamples hashes the concatenated on-disk bytes of the given samples.
func HashSamples(r io.ReaderAt, samples []mp4.Sample) (string, error) {
	h := sha256.New()
	if err := writeSamples(h, r, samples); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writeSamples(h hash.Hash, r io.ReaderAt, samples []mp4.Sample) error {
	for _, s := range samples {
		if s.Size <= 0 {
			return fmt.Errorf("sample %d has non-positive size %d", s.Index, s.Size)
		}
		if _, err := io.Copy(h, io.NewSectionReader(r, s.Offset, s.Size)); err != nil {
			return fmt.Errorf("read sample %d at %d: %w", s.Index, s.Offset, err)
		}
	}
	return nil
}

// CompareTrackSegments recomputes every segment hash of one track and
// reports per-segment results. A read failure becomes a result with Err set
// rather than aborting the whole verification.
func CompareTrackSegments(f *os.File, trackID uint32, samples []mp4.Sample, segments []manifest.Segment) ([]SegmentResult, error) {
	if len(segments) == 0 {
		return nil, nil
	}
	results := make([]SegmentResult, 0, len(segments))
	for _, seg := range segments {
		cover, err := SegmentSamples(samples, seg.MediaTimeTicks, seg.DurationTicks)
		if err != nil {
			return nil, clock.Wrap(trackID, 0, clock.StageVerify, "segment", err)
		}
		res := SegmentResult{TrackID: trackID, Name: seg.Name, Want: seg.SHA256}
		if len(cover) == 0 {
			// An empty window (e.g. an empty edit) has the hash of no bytes.
			res.Got, res.Match = HashBytes(nil), seg.SHA256 == HashBytes(nil)
			results = append(results, res)
			continue
		}
		got, err := HashSamples(f, cover)
		if err != nil {
			res.Err = err
			results = append(results, res)
			continue
		}
		res.Got = got
		res.Match = got == seg.SHA256
		results = append(results, res)
	}
	return results, nil
}

// Aggregate combines per-segment hashes into one stable digest. Segments
// are ordered by track then name so the digest never depends on map order.
func Aggregate(results []SegmentResult) string {
	ordered := append([]SegmentResult(nil), results...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].TrackID != ordered[j].TrackID {
			return ordered[i].TrackID < ordered[j].TrackID
		}
		return ordered[i].Name < ordered[j].Name
	})
	h := sha256.New()
	for _, r := range ordered {
		fmt.Fprintf(h, "%d\x1f%s\x1f%s\n", r.TrackID, r.Name, r.Got)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// CountMatches returns how many results matched and how many were checked.
func CountMatches(results []SegmentResult) (matched, total int) {
	for _, r := range results {
		total++
		if r.Match {
			matched++
		}
	}
	return matched, total
}
