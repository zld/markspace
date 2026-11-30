// Package pipeline connects EBML parsing, the shared timeline, the audio
// transform and the RTP/MP4 validation into one deterministic kernel. Every
// run ends in a structured report whose summary is stable across re-runs.
package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"sort"

	"mediacore/internal/audio"
	"mediacore/internal/ebml"
	"mediacore/internal/timeline"
)

// Fixed budgets from the acceptance contract.
const (
	ParseBudgetBytes  int64 = 64 * 1024 * 1024 // 64 MiB
	OutputBudgetBytes int64 = 8 * 1024 * 1024  // 8 MiB
)

// Stage names used in status and error reporting.
const (
	StageParse     = "parse"
	StageTransform = "transform"
	StageValidate  = "validate"
)

// Stage statuses.
const (
	StatusOK        = "ok"
	StatusRecovered = "recovered"
	StatusFailed    = "failed"
	StatusSkipped   = "skipped"
)

// BudgetUsage reports one fixed budget and its actual consumption.
type BudgetUsage struct {
	Name     string `json:"name"`
	Limit    int64  `json:"limit_bytes"`
	Used     int64  `json:"used_bytes"`
	Exceeded bool   `json:"exceeded"`
}

// StageReport captures one pipeline stage, preserving offsets on failure.
type StageReport struct {
	Name   string             `json:"name"`
	Status string             `json:"status"`
	Errors []ebml.MediaError  `json:"errors,omitempty"`
	Budget *BudgetUsage       `json:"budget,omitempty"`
	Detail map[string]float64 `json:"detail,omitempty"`
}

// RTPStats summarizes the generated real-time audio packets.
type RTPStats struct {
	PacketCount   int    `json:"packet_count"`
	FirstSequence uint16 `json:"first_sequence"`
	LastSequence  uint16 `json:"last_sequence"`
	FirstTS       uint32 `json:"first_timestamp"`
	LastTS        uint32 `json:"last_timestamp"`
	PayloadBytes  int64  `json:"payload_bytes"`
	SSRC          uint32 `json:"ssrc"`
	PayloadType   uint8  `json:"payload_type"`
}

// MP4CrossCheck records the go-mp4 structural verification of the export.
type MP4CrossCheck struct {
	BoxCount   int    `json:"box_count"`
	FTypOffset int64  `json:"ftyp_offset"`
	MDatOffset int64  `json:"mdat_offset"`
	MDatBytes  int64  `json:"mdat_payload_bytes"`
	TotalBytes int64  `json:"total_bytes"`
	OK         bool   `json:"ok"`
	Note       string `json:"note,omitempty"`
}

// CacheVerdict records the index/cache lifecycle decision for one run.
type CacheVerdict struct {
	IndexReason string                `json:"index_reason,omitempty"`
	CacheReason string                `json:"cache_reason,omitempty"`
	ReusedCache bool                  `json:"reused_cache"`
	Fingerprint timeline.Fingerprint  `json:"fingerprint"`
	Previous    *timeline.Fingerprint `json:"previous,omitempty"`
}

// Report is the full structured output of a pipeline run.
type Report struct {
	InputPath     string              `json:"input_path"`
	ExitCode      int                 `json:"exit_code"`
	TrackCount    int                 `json:"track_count"`
	ParsedBlocks  int                 `json:"parsed_blocks"`
	InputFrames   int64               `json:"input_frames"`
	OutputFrames  int64               `json:"output_frames"`
	SampleRate    int                 `json:"sample_rate"`
	Channels      int                 `json:"channels"`
	LUFS          float64             `json:"integrated_lufs"`
	TruePeakDBTP  float64             `json:"true_peak_dbtp"`
	LoudnessError float64             `json:"loudness_error_lu"`
	PeakOK        bool                `json:"peak_ok"`
	VerdictPass   bool                `json:"verdict_pass"`
	RTP           RTPStats            `json:"rtp"`
	MP4           MP4CrossCheck       `json:"mp4_cross_check"`
	Intervals     []audio.Interval    `json:"anomaly_intervals"`
	Budgets       []BudgetUsage       `json:"budgets"`
	Stages        []StageReport       `json:"stages"`
	Cache         CacheVerdict        `json:"cache"`
	PerTrack      []audio.TrackOutput `json:"per_track,omitempty"`
	Summary       string              `json:"summary"`
}

// computeSummary hashes the canonical JSON of the report (excluding the
// summary field itself and volatile filesystem paths) so identical inputs
// produce identical summaries even across different output directories.
func (r *Report) computeSummary() string {
	cp := *r
	cp.Summary = ""
	cp.InputPath = filepath.Base(r.InputPath) // drop volatile directory prefix
	b, err := json.Marshal(cp)
	if err != nil {
		// Deterministic fallback that never depends on map order.
		b = []byte(cp.InputPath)
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:16])
}

// sortIntervals keeps interval output deterministic.
func sortIntervals(iv []audio.Interval) {
	sort.SliceStable(iv, func(i, j int) bool {
		if iv[i].StartNanos != iv[j].StartNanos {
			return iv[i].StartNanos < iv[j].StartNanos
		}
		return iv[i].Kind < iv[j].Kind
	})
}
