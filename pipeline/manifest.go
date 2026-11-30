// Package pipeline turns parsed media, index state and alignment decisions
// into a reviewable, reproducible manifest.
package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"

	"mediad/index"
	"mediad/media"
	"mediad/timeline"
)

// ManifestVersion is bumped whenever the manifest schema changes.
const ManifestVersion = 1

// Manifest is the reviewable output of one batch job. Its digest is stable for
// identical inputs and identical processing decisions, which is what makes the
// resume test meaningful.
type Manifest struct {
	Version         int              `json:"version"`
	JobKey          string           `json:"job_key"`
	Range           TimeRange        `json:"time_range"`
	Representations []Representation `json:"representations"`
	Segments        []Segment        `json:"segments"`
	Inputs          []InputRecord    `json:"inputs"`
	Issues          []timeline.Issue `json:"issues,omitempty"`
	// Summary captures derived acceptance statistics.
	Summary Summary `json:"summary"`
}

// TimeRange is the covered media window, in seconds as exact rationals.
type TimeRange struct {
	Start timeline.Rational `json:"start"`
	End   timeline.Rational `json:"end"`
}

// Representation describes an input rendition in the manifest.
type Representation struct {
	Name      string            `json:"name"`
	InputPath string            `json:"input_path"`
	TrackID   uint32            `json:"track_id"`
	Timescale uint32            `json:"timescale"`
	FrameDur  uint64            `json:"frame_duration_ticks"`
	FrameSec  timeline.Rational `json:"frame_seconds"`
}

// Segment is one aligned row: a shared time range plus per-representation
// byte ranges.
type Segment struct {
	Index   int               `json:"index"`
	Start   timeline.Rational `json:"start"`
	End     timeline.Rational `json:"end"`
	Digest  string            `json:"digest"`
	Members []Member          `json:"members"`
}

// Member is one representation's contribution to a segment.
type Member struct {
	Representation string `json:"representation"`
	MoofOff        int64  `json:"moof_off"`
	ByteLen        int64  `json:"byte_len"`
	StartTicks     uint64 `json:"start_ticks"`
	EndTicks       uint64 `json:"end_ticks"`
	Timescale      uint32 `json:"timescale"`
}

// InputRecord names an input and the fingerprints that produced the manifest.
type InputRecord struct {
	Path       string       `json:"path"`
	Size       int64        `json:"size"`
	Container  index.Digest `json:"container"`
	Metadata   index.Digest `json:"metadata"`
	Content    index.Digest `json:"content"`
	ParseIndex index.Digest `json:"parse_index"`
	Status     string       `json:"status"`
}

// Summary holds acceptance statistics. Only self-generated fixtures are in
// scope; these numbers are not claims about arbitrary input.
type Summary struct {
	AlignedSegments int     `json:"aligned_segments"`
	MaxFrameError   float64 `json:"max_frame_error"`
	AVSyncMS        float64 `json:"av_sync_ms"`
	LossRecovery    float64 `json:"loss_recovery_rate"`
	LatencyP95MS    float64 `json:"latency_p95_ms"`
	IndexReused     bool    `json:"index_reused"`
}

// Digest computes the canonical manifest digest. Volatile fields (timestamps,
// timing measurements) are excluded so that a resumed run produces the same
// value as a continuous one.
func (m Manifest) Digest() (string, error) {
	// Status is a run observation (parsed vs reused), not manifest content:
	// including it would make a resumed run and a continuous run disagree.
	inputs := make([]digestInput, 0, len(m.Inputs))
	for _, in := range sortedInputs(m.Inputs) {
		inputs = append(inputs, digestInput{Path: in.Path, Size: in.Size, Container: in.Container,
			Metadata: in.Metadata, Content: in.Content, ParseIndex: in.ParseIndex})
	}
	canon := struct {
		Version         int              `json:"version"`
		JobKey          string           `json:"job_key"`
		Range           TimeRange        `json:"time_range"`
		Representations []Representation `json:"representations"`
		Segments        []Segment        `json:"segments"`
		Inputs          []digestInput    `json:"inputs"`
		Issues          []timeline.Issue `json:"issues"`
	}{
		Version: m.Version, JobKey: m.JobKey, Range: m.Range,
		Representations: m.Representations, Segments: m.Segments,
		Inputs: inputs, Issues: m.Issues,
	}
	data, err := json.Marshal(canon)
	if err != nil {
		return "", fmt.Errorf("pipeline: canonicalise manifest: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// digestInput is the stable projection of an InputRecord.
type digestInput struct {
	Path       string       `json:"path"`
	Size       int64        `json:"size"`
	Container  index.Digest `json:"container"`
	Metadata   index.Digest `json:"metadata"`
	Content    index.Digest `json:"content"`
	ParseIndex index.Digest `json:"parse_index"`
}

// sortedInputs orders inputs by path so the digest does not depend on scan
// order.
func sortedInputs(in []InputRecord) []InputRecord {
	out := append([]InputRecord(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// BuildOptions describes one batch job's inputs and decisions.
type BuildOptions struct {
	JobKey string
	// Rows are the canonical manifest rows produced by the alignment plan.
	Rows        []Segment
	Reps        []media.Representation
	Inputs      []index.Fingerprint
	InputStatus map[string]string
	Issues      timeline.Issues
	Summary     Summary
}

// Build assembles a manifest from canonical rows. Segment order follows the
// rows; members are already sorted by representation name.
func Build(opts BuildOptions) (*Manifest, error) {
	m := &Manifest{Version: ManifestVersion, JobKey: opts.JobKey}
	if len(opts.Rows) == 0 {
		return nil, fmt.Errorf("pipeline: no manifest rows")
	}
	m.Range = TimeRange{Start: opts.Rows[0].Start, End: opts.Rows[len(opts.Rows)-1].End}
	for _, r := range opts.Reps {
		m.Representations = append(m.Representations, Representation{
			Name: r.Name, InputPath: r.Path, TrackID: r.TrackID,
			Timescale: r.Timescale, FrameDur: r.FrameDur,
			FrameSec: timeline.Rational{Num: int64(r.FrameDur), Den: int64(r.Timescale)},
		})
	}
	sort.Slice(m.Representations, func(i, j int) bool { return m.Representations[i].Name < m.Representations[j].Name })

	for _, row := range opts.Rows {
		m.Segments = append(m.Segments, row)
	}
	for _, fp := range opts.Inputs {
		status := opts.InputStatus[fp.Path]
		if status == "" {
			status = "parsed"
		}
		m.Inputs = append(m.Inputs, InputRecord{
			Path: fp.Path, Size: fp.Size, Container: fp.Container,
			Metadata: fp.Metadata, Content: fp.Content, ParseIndex: fp.ParseIndex,
			Status: status,
		})
	}
	sort.Slice(m.Inputs, func(i, j int) bool { return m.Inputs[i].Path < m.Inputs[j].Path })
	m.Issues = opts.Issues.Sorted()
	m.Summary = opts.Summary
	m.Summary.AlignedSegments = len(m.Segments)
	return m, nil
}

// segmentDigest identifies one aligned row by its range and every member's
// byte range, so resegmentation is visible even when the time range matches.
func segmentDigest(s Segment) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d|%s|%s", s.Index, s.Start, s.End)
	for _, m := range s.Members {
		fmt.Fprintf(h, "|%s:%d:%d:%d:%d", m.Representation, m.MoofOff, m.ByteLen, m.StartTicks, m.EndTicks)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// toTicks converts an absolute second value to whole ticks in the given
// timescale. A value that is not an exact multiple of the tick interval is an
// error: rounding here would move a published cut point.
func toTicks(sec timeline.Rational, timescale uint32) (uint64, error) {
	if timescale == 0 {
		return 0, fmt.Errorf("zero timescale")
	}
	if sec.Num < 0 || sec.Den <= 0 {
		return 0, fmt.Errorf("invalid time %s", sec)
	}
	// sec * timescale must be an integer: sec.Num*timescale / sec.Den.
	num := new(big.Int).Mul(big.NewInt(sec.Num), big.NewInt(int64(timescale)))
	den := big.NewInt(sec.Den)
	q, r := new(big.Int).QuoRem(num, den, new(big.Int))
	if r.Sign() != 0 {
		return 0, fmt.Errorf("%s is not an exact multiple of 1/%d s", sec, timescale)
	}
	if !q.IsUint64() {
		return 0, fmt.Errorf("%s overflows %d ticks", sec, timescale)
	}
	return q.Uint64(), nil
}
