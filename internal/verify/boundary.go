// Package verify performs the end-to-end checks on recovered, aligned
// renditions: audio/video synchronization, boundary drift and a deterministic
// digest of the complete run summary so identical seeds reproduce byte-for-byte.
package verify

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"

	"mediapipeline/internal/clock"
	"mediapipeline/internal/model"
)

// AVSyncMS measures the largest presentation-time gap between the video and
// audio tracks over their shared timeline. Both inputs are nanosecond
// timestamps already mapped onto the common clock.
func AVSyncMS(videoNS, audioNS []clock.NS) float64 {
	if len(videoNS) == 0 || len(audioNS) == 0 {
		return 0
	}
	var worst clock.NS
	for i := 0; i < len(videoNS) && i < len(audioNS); i++ {
		if d := clock.Abs(videoNS[i] - audioNS[i]); d > worst {
			worst = d
		}
	}
	return float64(worst) / 1e6
}

// BoundaryReport is the final per-run verification surface.
type BoundaryReport struct {
	AVSyncMS     float64             `json:"av_sync_ms"`
	LossRecovery float64             `json:"loss_recovery_rate"`
	P95LatencyMS float64             `json:"p95_latency_ms"`
	BoundaryMS   float64             `json:"rendition_boundary_ms"`
	ConfigReason string              `json:"config_reason"`
	ErrorCode    string              `json:"error_code"`
	Digest       string              `json:"digest"`
	TrackErrors  []*model.MediaError `json:"track_errors,omitempty"`
}

// Aggregate combines per-layer metrics into one report. Recovery and latency
// are the worst-case across layers; boundary drift is the maximum observed.
func Aggregate(
	avSyncMS, maxBoundaryMS, p95LatencyMS float64,
	recoveryByLayer map[string]float64,
	reason string,
	errs []*model.MediaError,
) *BoundaryReport {
	r := &BoundaryReport{
		AVSyncMS:     round3(avSyncMS),
		BoundaryMS:   round3(maxBoundaryMS),
		P95LatencyMS: round3(p95LatencyMS),
		ConfigReason: reason,
		ErrorCode:    model.CodeOK,
		TrackErrors:  errs,
	}
	worst := 1.0
	for _, rate := range recoveryByLayer {
		if rate < worst {
			worst = rate
		}
	}
	r.LossRecovery = round4(worst)
	if len(errs) > 0 {
		r.ErrorCode = errs[0].Code
	}
	return r
}

// Digest produces a stable SHA-256 over the canonical JSON of the report
// (without its own digest field). JSON map keys are sorted, so the same input
// always yields the same hash.
func Digest(r *BoundaryReport) (string, error) {
	cp := *r
	cp.Digest = ""
	b, err := json.Marshal(canonical(cp))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// canonical round-trips through interface{} so encoding/json applies its
// deterministic key ordering regardless of struct tag order.
func canonical(v interface{}) interface{} {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out interface{}
	if err := json.Unmarshal(b, &out); err != nil {
		return v
	}
	return out
}

// StableDigest hashes an arbitrary ordered sequence of strings; used by the
// pipeline to fingerprint per-layer recovery results for rerun comparisons.
func StableDigest(parts []string) string {
	sorted := append([]string(nil), parts...)
	sort.Strings(sorted)
	b, _ := json.Marshal(sorted)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func round3(v float64) float64 { return float64(int64(v*1000+0.5)) / 1000 }
func round4(v float64) float64 { return float64(int64(v*10000+0.5)) / 10000 }
