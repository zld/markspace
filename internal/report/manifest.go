// Package report builds the per-item reconciliation manifest. Every output
// sample is recorded with its full provenance and a stable SHA-256 digest; the
// manifest is serialized in a fixed order so identical inputs always produce
// identical digests across re-runs.
package report

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strings"

	"mediarc/internal/media"
)

// ItemRecord is one reconciled output sample with source provenance and the
// exact time/byte deltas measured against the input.
type ItemRecord struct {
	SourceFile        string
	SourceTrack       uint32
	SourceSampleStart uint32 // half-open sample index interval
	SourceSampleEnd   uint32
	TargetTrack       uint32
	TimeDeltaTicks    int64
	ByteDelta         int64
	SampleSHA256      string
}

// TrackSummary captures per-track counts for the manifest header.
type TrackSummary struct {
	TrackID     uint32
	Kind        string
	CodecType   string
	SampleCount int
	Timescale   uint32
}

// RTPSummary captures one SSRC's reorder/recovery counters.
type RTPSummary struct {
	SSRC          uint32
	Received      int
	Duplicates    int
	Reordered     int
	Late          int
	Lost          int
	Recovered     int
	Gaps          int
	WindowShrinks int
	WindowExpands int
	MaxWindow     int
}

// Failure is one structured, offset-pinned fault and its disposition.
type Failure struct {
	Stage     string
	Code      string
	TrackID   uint32
	Offset    int64
	Detail    string
	Recovered bool
	Rejected  bool
}

// Manifest is the full deterministic reconciliation result.
type Manifest struct {
	SourceFile string
	OutputFile string
	MovieScale uint32

	Tracks []TrackSummary
	Items  []ItemRecord
	RTP    []RTPSummary

	Failures []Failure

	TotalSamples      int
	MaxTimeDeltaTicks int64
	MaxByteDelta      int64

	InputSHA256  string
	OutputSHA256 string
	ManifestSHA  string
}

// HashBytes returns the lowercase hex SHA-256 of b.
func HashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// AddItem appends an item and updates the running max absolute deltas.
func (m *Manifest) AddItem(r ItemRecord) {
	if td := abs64(r.TimeDeltaTicks); td > m.MaxTimeDeltaTicks {
		m.MaxTimeDeltaTicks = td
	}
	if bd := abs64(r.ByteDelta); bd > m.MaxByteDelta {
		m.MaxByteDelta = bd
	}
	m.Items = append(m.Items, r)
	m.TotalSamples++
}

// AddFailure records a structured media error with its disposition.
func (m *Manifest) AddFailure(f Failure) { m.Failures = append(m.Failures, f) }

// FailureFromMedia converts a *media.Error into a manifest Failure.
func FailureFromMedia(err error, recovered bool) Failure {
	me := media.AsError(err)
	if me == nil {
		return Failure{Stage: "unknown", Code: "UNKNOWN", Detail: err.Error(), Rejected: !recovered}
	}
	return Failure{
		Stage:     me.Stage,
		Code:      me.Code,
		TrackID:   me.TrackID,
		Offset:    me.Offset,
		Detail:    me.Detail,
		Recovered: recovered,
		Rejected:  !recovered,
	}
}

// canonical renders the manifest to a fixed-order, field-separated text whose
// SHA-256 is stable for the same logical content regardless of map iteration
// or the absolute output directory.
func (m *Manifest) canonical() string {
	var b strings.Builder
	// Only content hashes enter the digest; file paths are environment-specific
	// and excluded so the same input yields the same digest in any directory.
	fmt.Fprintf(&b, "scale=%d in=%s outsha=%s\n",
		m.MovieScale, m.InputSHA256, m.OutputSHA256)

	tracks := append([]TrackSummary(nil), m.Tracks...)
	sort.SliceStable(tracks, func(i, j int) bool { return tracks[i].TrackID < tracks[j].TrackID })
	for _, t := range tracks {
		fmt.Fprintf(&b, "T|%d|%s|%s|%d|%d\n", t.TrackID, t.Kind, t.CodecType, t.SampleCount, t.Timescale)
	}
	rtp := append([]RTPSummary(nil), m.RTP...)
	sort.SliceStable(rtp, func(i, j int) bool { return rtp[i].SSRC < rtp[j].SSRC })
	for _, r := range rtp {
		fmt.Fprintf(&b, "R|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d|%d\n",
			r.SSRC, r.Received, r.Duplicates, r.Reordered, r.Late, r.Lost,
			r.Recovered, r.Gaps, r.WindowShrinks, r.WindowExpands, r.MaxWindow)
	}
	// Defensive copy: never mutate the caller's item order.
	items := append([]ItemRecord(nil), m.Items...)
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].TargetTrack != items[j].TargetTrack {
			return items[i].TargetTrack < items[j].TargetTrack
		}
		return items[i].SourceSampleStart < items[j].SourceSampleStart
	})
	for _, it := range items {
		fmt.Fprintf(&b, "M|%d|%d|%d|%d|%d|%d|%s\n",
			it.SourceTrack, it.SourceSampleStart, it.SourceSampleEnd,
			it.TargetTrack, it.TimeDeltaTicks, it.ByteDelta, it.SampleSHA256)
	}
	failures := append([]Failure(nil), m.Failures...)
	sort.SliceStable(failures, func(i, j int) bool {
		if failures[i].Stage != failures[j].Stage {
			return failures[i].Stage < failures[j].Stage
		}
		return failures[i].Offset < failures[j].Offset
	})
	for _, f := range failures {
		fmt.Fprintf(&b, "F|%s|%s|%d|%d|%t|%t|%s\n",
			f.Stage, f.Code, f.TrackID, f.Offset, f.Recovered, f.Rejected, f.Detail)
	}
	return b.String()
}

// Digest computes and caches the stable manifest digest.
func (m *Manifest) Digest() string {
	m.ManifestSHA = HashBytes([]byte(m.canonical()))
	return m.ManifestSHA
}

// WriteText writes the human-readable acceptance report.
func (m *Manifest) WriteText(w io.Writer) error {
	if m.ManifestSHA == "" {
		m.Digest()
	}
	fmt.Fprintf(w, "source=%s\n", m.SourceFile)
	fmt.Fprintf(w, "output=%s\n", m.OutputFile)
	fmt.Fprintf(w, "movie_timescale=%d total_samples=%d\n", m.MovieScale, m.TotalSamples)
	for _, t := range m.Tracks {
		fmt.Fprintf(w, "track id=%d kind=%s codec=%s timescale=%d samples=%d\n",
			t.TrackID, t.Kind, t.CodecType, t.Timescale, t.SampleCount)
	}
	for _, r := range m.RTP {
		fmt.Fprintf(w, "rtp ssrc=%d recv=%d dup=%d reorder=%d late=%d lost=%d recovered=%d gaps=%d win[shrink=%d expand=%d max=%d]\n",
			r.SSRC, r.Received, r.Duplicates, r.Reordered, r.Late, r.Lost,
			r.Recovered, r.Gaps, r.WindowShrinks, r.WindowExpands, r.MaxWindow)
	}
	for _, it := range m.Items {
		fmt.Fprintf(w, "map src=%s track=%d sample=[%d,%d) -> track=%d dt=%d db=%d sha=%s\n",
			it.SourceFile, it.SourceTrack, it.SourceSampleStart, it.SourceSampleEnd,
			it.TargetTrack, it.TimeDeltaTicks, it.ByteDelta, it.SampleSHA256)
	}
	fmt.Fprintf(w, "max_time_delta_ticks=%d\n", m.MaxTimeDeltaTicks)
	fmt.Fprintf(w, "max_byte_delta=%d\n", m.MaxByteDelta)
	if len(m.Failures) == 0 {
		fmt.Fprintln(w, "failures=none")
	}
	for _, f := range m.Failures {
		disp := "rejected"
		if f.Recovered {
			disp = "recovered"
		}
		fmt.Fprintf(w, "failure stage=%s code=%s track=%d offset=%d disposition=%s detail=%s\n",
			f.Stage, f.Code, f.TrackID, f.Offset, disp, f.Detail)
	}
	fmt.Fprintf(w, "input_sha256=%s\n", m.InputSHA256)
	fmt.Fprintf(w, "output_sha256=%s\n", m.OutputSHA256)
	fmt.Fprintf(w, "manifest_sha256=%s\n", m.ManifestSHA)
	return nil
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
