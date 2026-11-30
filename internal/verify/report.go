// Package verify turns pipeline outcomes into an item-by-item
// verification report. Each row carries the exact fields required for
// terminal acceptance, and the whole report has a stable SHA-256
// summary over the canonically ordered items, so rerunning a
// completed job reproduces the same digest.
package verify

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"mediavault/internal/archive"
	"mediavault/internal/clock"
)

// Item is one verified block/event row.
type Item struct {
	SampleID         string         `json:"sample_id"`
	BlockIndex       int            `json:"block_index"`
	SourceSamples    [2]int64       `json:"source_samples"`
	OutputSamples    [2]int64       `json:"output_samples"`
	TimeErrorSamples clock.Rational `json:"time_error_samples"`
	ByteOffset       int64          `json:"byte_offset"`
	ArchiveOffset    int64          `json:"archive_offset"`
	FailureCode      string         `json:"failure_code"`
	SHA256           string         `json:"sha256"`
	Status           string         `json:"status"`
}

// Report aggregates verified items and a stable overall summary.
type Report struct {
	SampleID   string `json:"sample_id"`
	Items      []Item `json:"items"`
	Checked    int    `json:"checked"`
	Failures   int    `json:"failures"`
	// EventMappings is the number of event-to-sample mappings, which
	// must equal the number of input events for a healthy sample.
	EventMappings int    `json:"event_mappings"`
	ZeroErrorMaps int    `json:"zero_error_mappings"`
	Summary       string `json:"summary_sha256"`
	VolumeBytes   int64  `json:"volume_bytes"`
	VolumeTarget  int64  `json:"volume_target,omitempty"`
	VolumeOver    bool   `json:"volume_over_target,omitempty"`
}

// Add appends one row, keeping report order deterministic.
func (r *Report) Add(it Item) {
	if it.SampleID == "" {
		it.SampleID = r.SampleID
	}
	r.Items = append(r.Items, it)
	r.Checked++
	if it.FailureCode != "" || it.Status == archive.StatusCorrupt {
		r.Failures++
	}
}

// Finalize computes the stable summary digest over the canonical JSON
// of the ordered items. The digest depends only on item content.
func (r *Report) Finalize() error {
	canonical, err := json.Marshal(r.Items)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(canonical)
	r.Summary = hex.EncodeToString(sum[:])
	return nil
}

// Header is the exact terminal column set required for acceptance.
const Header = "sample_id block_index source_samples output_samples " +
	"time_error_samples byte_offset archive_offset failure_code status sha256"

// Render writes a machine-readable, line-oriented report. The first
// line repeats Header so downstream checks can grep every field name.
func (r *Report) Render(w io.Writer) error {
	if _, err := fmt.Fprintln(w, Header); err != nil {
		return err
	}
	for _, it := range r.Items {
		row := strings.Join([]string{
			it.SampleID,
			fmt.Sprintf("%d", it.BlockIndex),
			fmt.Sprintf("[%d,%d)", it.SourceSamples[0], it.SourceSamples[1]),
			fmt.Sprintf("[%d,%d)", it.OutputSamples[0], it.OutputSamples[1]),
			it.TimeErrorSamples.String(),
			fmt.Sprintf("%d", it.ByteOffset),
			fmt.Sprintf("%d", it.ArchiveOffset),
			blank(it.FailureCode),
			it.Status,
			it.SHA256,
		}, " ")
		if _, err := fmt.Fprintln(w, row); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w,
		"checked=%d failures=%d event_mappings=%d zero_error_mappings=%d volume_bytes=%d volume_over_target=%t summary_sha256=%s\n",
		r.Checked, r.Failures, r.EventMappings, r.ZeroErrorMaps, r.VolumeBytes, r.VolumeOver, r.Summary)
	return err
}

func blank(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// VerifyBlock re-hashes an archived block payload and compares it with
// the manifest entry's digest, returning a failure code on mismatch.
func VerifyBlock(entry archive.BlockEntry, payload []byte) string {
	sum := sha256.Sum256(payload)
	if hex.EncodeToString(sum[:]) != entry.SHA256 {
		return archive.ErrBlockCorrupt
	}
	if entry.Status != archive.StatusCommitted {
		return archive.ErrManifest
	}
	return ""
}

// SetVolume records the delivered volume against the target. Quality
// gates are never relaxed to fit the target; an overshoot is reported
// truthfully instead.
func (r *Report) SetVolume(delivered, target int64) {
	r.VolumeBytes = delivered
	r.VolumeTarget = target
	r.VolumeOver = target > 0 && delivered > target
}
