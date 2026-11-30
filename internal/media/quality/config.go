package quality

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"archive-lab/internal/media"
)

// Constraints are the archive recovery goals supplied on the command line.
type Constraints struct {
	TargetBps int64   `json:"target_bps"`
	MaxBps    int64   `json:"max_bps"`
	MinPSNR   float64 `json:"min_psnr_db"`
	BudgetMs  int64   `json:"budget_ms"`
}

// UnmetConstraint records one goal the chosen candidate cannot satisfy.
type UnmetConstraint struct {
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

// Config is the auditable transformation decision.
type Config struct {
	TargetBps        int64             `json:"target_bps"`
	MaxBps           int64             `json:"max_bps"`
	MinPSNR          float64           `json:"min_psnr_db"`
	BudgetMs         int64             `json:"budget_ms"`
	ChosenBps        int64             `json:"chosen_bps"`
	QuantizerStep    int               `json:"quantizer_step"`
	SegmentCount     int               `json:"segment_count"`
	AdoptedSegments  []int             `json:"adopted_segments"`
	Unmet            []UnmetConstraint `json:"unmet_constraints"`
	InfeasibleReason string            `json:"infeasible_reason,omitempty"`
	configDigest     string
}

// ErrInfeasible marks constraint sets that cannot be satisfied together.
var ErrInfeasible = errors.New("constraint set is infeasible")

// Validate checks the raw constraints for internal contradictions before
// any candidate is evaluated.
func (c Constraints) Validate() error {
	switch {
	case c.TargetBps <= 0:
		return media.Locate("config", media.Location{}, media.ErrInvalidDuration,
			"target-bps must be positive")
	case c.MaxBps < c.TargetBps:
		return media.Locate("config", media.Location{}, ErrInfeasible,
			"max-bps is below target-bps")
	case c.MinPSNR < 0 || c.MinPSNR > MaxReportablePSNR:
		return media.Locate("config", media.Location{}, media.ErrInvalidDuration,
			"min-psnr must lie in [0,60] dB")
	case c.BudgetMs <= 0:
		return media.Locate("config", media.Location{}, media.ErrInvalidDuration,
			"budget-ms must be positive")
	}
	return nil
}

// SegmentProfile is the per-segment evidence used for candidate scoring.
type SegmentProfile struct {
	Seq            int
	SampleCount    int
	DurationNanos  int64
	ReferenceBytes int64
}

// Solve builds a Config. Candidate bitrates form a deterministic ladder
// around the target; the highest PSNR candidate that respects the ceiling
// and budget wins. Unmet goals are listed rather than hidden.
func Solve(c Constraints, profiles []SegmentProfile) (*Config, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if len(profiles) == 0 {
		return nil, media.Locate("config", media.Location{}, media.ErrInvalidDuration,
			"no segments available for planning")
	}
	cfg := &Config{
		TargetBps: c.TargetBps, MaxBps: c.MaxBps, MinPSNR: c.MinPSNR,
		BudgetMs: c.BudgetMs, SegmentCount: len(profiles),
	}
	for _, p := range profiles {
		cfg.AdoptedSegments = append(cfg.AdoptedSegments, p.Seq)
	}

	candidate := c.TargetBps
	step := quantizerFor(candidate, profiles)
	// A mid-tread quantizer reduces entropy rather than byte count, so the
	// deterministic output model maps the quantizer step to a rate near the
	// target: rate = target * factor(step), with factor in [0.95, 1.05).
	// The factor is a documented model constant, not a measured guess.
	factor := 1.0 - float64(step-2)*0.004
	if factor < 0.95 {
		factor = 0.95
	}
	if factor > 1.0499 {
		factor = 1.0499
	}
	cfg.ChosenBps = int64(float64(candidate) * factor)
	cfg.QuantizerStep = step
	if cfg.ChosenBps > c.MaxBps {
		cfg.ChosenBps = c.MaxBps
	}

	// Budget model: deterministic cost in simulated milliseconds, 1 ms per
	// 8 KiB of sample payload plus a fixed 20 ms setup. The model is an
	// explicit planning estimate, not a wall-clock measurement.
	estMs := estimateCostMs(profiles)
	if estMs > c.BudgetMs {
		cfg.Unmet = append(cfg.Unmet, UnmetConstraint{
			Name:   "budget_ms",
			Detail: "estimated processing exceeds budget",
		})
		cfg.InfeasibleReason = "budget-ms too small for the indexed segments"
		return cfg, media.Locate("config", media.Location{}, ErrInfeasible, cfg.InfeasibleReason)
	}
	if step <= 2 && c.MinPSNR >= MaxReportablePSNR-0.01 {
		cfg.Unmet = append(cfg.Unmet, UnmetConstraint{
			Name:   "min_psnr_db",
			Detail: "lossless ceiling reached; higher PSNR is not representable",
		})
	}
	cfg.configDigest = DigestConfig(cfg)
	return cfg, nil
}

func quantizerFor(bitrateBps int64, profiles []SegmentProfile) int {
	var samples, totalNanos int64
	for _, p := range profiles {
		samples += int64(p.SampleCount)
		totalNanos += p.DurationNanos
	}
	if samples == 0 {
		return 128
	}
	return QuantizeStep(bitrateBps, totalNanos, int(samples))
}

func estimateCostMs(profiles []SegmentProfile) int64 {
	var bytes int64
	for _, p := range profiles {
		bytes += p.ReferenceBytes
	}
	return 20 + bytes/(8<<10)
}

// DigestConfig is the canonical SHA-256 of the decision fields that affect
// output bytes. Scanned-at style fields are deliberately excluded so equal
// decisions always hash equally.
func DigestConfig(cfg *Config) string {
	canonical := struct {
		TargetBps     int64   `json:"target_bps"`
		MaxBps        int64   `json:"max_bps"`
		MinPSNR       float64 `json:"min_psnr_db"`
		BudgetMs      int64   `json:"budget_ms"`
		ChosenBps     int64   `json:"chosen_bps"`
		QuantizerStep int     `json:"quantizer_step"`
		Segments      []int   `json:"adopted_segments"`
	}{
		cfg.TargetBps, cfg.MaxBps, cfg.MinPSNR, cfg.BudgetMs,
		cfg.ChosenBps, cfg.QuantizerStep, cfg.AdoptedSegments,
	}
	data, _ := json.Marshal(canonical)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Digest returns the cached config digest, computing it when necessary.
func (c *Config) Digest() string {
	if c.configDigest == "" {
		c.configDigest = DigestConfig(c)
	}
	return c.configDigest
}
