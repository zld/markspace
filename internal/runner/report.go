package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"archive-lab/internal/manifest/scan"
	"archive-lab/internal/media"
	"archive-lab/internal/media/quality"
)

// Report is the terminal JSON document. Every acceptance field is present;
// metrics that could not be computed are explicitly marked rather than
// fabricated.
type Report struct {
	TargetBps        int64                     `json:"target_bps"`
	ActualBps        int64                     `json:"actual_bps"`
	BitrateErrorPct  float64                   `json:"bitrate_error_pct"`
	PSNRDB           float64                   `json:"psnr_db"`
	PSNRAvailable    bool                      `json:"psnr_available"`
	PlaylistDriftMs  float64                   `json:"playlist_drift_ms"`
	InputSHA         string                    `json:"input_sha256"`
	ConfigSHA        string                    `json:"config_sha256"`
	ReportSHA        string                    `json:"report_sha256"`
	IndexRebuilt     bool                      `json:"index_rebuilt"`
	CacheState       string                    `json:"cache"`
	CompletedSegs    int                       `json:"completed_segments"`
	TotalSegments    int                       `json:"total_segments"`
	UnmetConstraints []quality.UnmetConstraint `json:"unmet_constraints,omitempty"`
}

// round3 keeps report numbers stable across repeated runs.
func round3(v float64) float64 {
	return float64(int64(v*1000+0.5)) / 1000
}

func buildReport(idx *scan.Index, cfg *quality.Config, entry *Entry, tl *media.Timeline) *Report {
	var outputBytes, durationNanos, psnrWeight int64
	var psnrSum float64
	for _, r := range entry.Segments {
		outputBytes += r.OutputBytes
		durationNanos += r.DurationNanos
		if r.PSNRAvailable && r.Samples > 0 {
			psnrSum += r.PSNRDB * float64(r.Samples)
			psnrWeight += int64(r.Samples)
		}
	}
	// actual bps = output bits over elapsed seconds, integer derived.
	var actualBps int64
	if durationNanos > 0 {
		actualBps = outputBytes * 8 * media.NanoPerSecond / durationNanos
	}
	errPct := 0.0
	if cfg.TargetBps > 0 {
		errPct = round3(float64(actualBps-cfg.TargetBps) / float64(cfg.TargetBps) * 100)
	}
	r := &Report{
		TargetBps:        cfg.TargetBps,
		ActualBps:        actualBps,
		BitrateErrorPct:  errPct,
		PSNRAvailable:    psnrWeight > 0,
		PlaylistDriftMs:  round3(float64(tl.DriftNanos()) / 1e6),
		InputSHA:         idx.InputDigest,
		ConfigSHA:        cfg.Digest(),
		IndexRebuilt:     false,
		CacheState:       StatusMiss,
		CompletedSegs:    len(entry.Completed),
		TotalSegments:    len(idx.Playlist.AllSegments()),
		UnmetConstraints: cfg.Unmet,
	}
	if psnrWeight > 0 {
		r.PSNRDB = round3(psnrSum / float64(psnrWeight))
	}
	r.ReportSHA = digestReport(r)
	return r
}

// digestReport hashes the decision and measurement fields that must be
// identical for identical input plus config. Cache/index bookkeeping is
// excluded so repeated runs hash equally.
func digestReport(r *Report) string {
	canonical := struct {
		TargetBps       int64   `json:"target_bps"`
		ActualBps       int64   `json:"actual_bps"`
		BitrateErrorPct float64 `json:"bitrate_error_pct"`
		PSNRDB          float64 `json:"psnr_db"`
		PSNRAvailable   bool    `json:"psnr_available"`
		PlaylistDriftMs float64 `json:"playlist_drift_ms"`
		InputSHA        string  `json:"input_sha256"`
		ConfigSHA       string  `json:"config_sha256"`
	}{
		r.TargetBps, r.ActualBps, r.BitrateErrorPct, r.PSNRDB,
		r.PSNRAvailable, r.PlaylistDriftMs, r.InputSHA, r.ConfigSHA,
	}
	data, _ := json.Marshal(canonical)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
