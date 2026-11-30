// Package config derives an output encoding configuration from measured input
// facts. Every choice records the measurement it used, the constraint it had
// to satisfy and a human-readable reason, so the numbers can be checked.
package config

import (
	"fmt"
	"math"
	"sort"
	"time"

	"avpipe/internal/model"
	"avpipe/internal/repair"
	"avpipe/internal/scan"
)

// Limits are the operator-supplied constraints.
type Limits struct {
	TargetCoverage float64
	MaxKbps        int
	BudgetMS       int
}

// DefaultLimits returns the documented defaults.
func DefaultLimits() Limits {
	return Limits{TargetCoverage: 0.75, MaxKbps: 900, BudgetMS: 80}
}

// Measurement records what the pipeline actually observed.
type Measurement struct {
	Samples        int
	UsableSamples  int
	TotalBytes     int64
	DurationNS     int64
	Transitions    int
	ScanRepairTime time.Duration
	StoppedTracks  int
	Truncated      int
}

// Allocation is the per-track share of the bitrate budget.
type Allocation struct {
	Track        int     `json:"track"`
	Kind         string  `json:"kind"`
	Weight       int     `json:"weight"`
	Kbps         int     `json:"kbps"`
	MeasuredKbps float64 `json:"measured_kbps"`
	Reason       string  `json:"reason"`
}

// Rationale is one printed measurement/constraint/decision triple.
type Rationale struct {
	Item       string `json:"item"`
	Measured   string `json:"measured"`
	Constraint string `json:"constraint"`
	Decision   string `json:"decision"`
}

// Config is the derived conversion configuration.
type Config struct {
	Coverage         float64      `json:"coverage"`
	Kbps             int          `json:"kbps"`
	BudgetMS         int          `json:"budget_ms"`
	Allocations      []Allocation `json:"allocations"`
	Measurement      Measurement  `json:"measurement"`
	Rationale        []Rationale  `json:"rationale"`
	Feasible         bool         `json:"feasible"`
	InfeasibleReason string       `json:"infeasible_reason,omitempty"`
}

// Digest is the stable identity of a derived configuration, used to bind
// checkpoints and manifests to the parameters that produced them.
func (c *Config) Digest() string {
	parts := []string{fmt.Sprintf("coverage=%.6f", c.Coverage), fmt.Sprintf("kbps=%d", c.Kbps), fmt.Sprintf("budget=%d", c.BudgetMS)}
	for _, a := range c.Allocations {
		parts = append(parts, fmt.Sprintf("track=%d:%d", a.Track, a.Kbps))
	}
	return scan.DigestStrings(parts...)
}

// Measure collects the facts the derivation needs.
func Measure(idx *scan.Index, rep *repair.Report, elapsed time.Duration) Measurement {
	m := Measurement{Samples: idx.SampleCount(), Transitions: idx.Boundaries(), ScanRepairTime: elapsed}
	var endNS int64
	for i := range rep.Tracks {
		tr := &rep.Tracks[i]
		m.UsableSamples += len(tr.Samples)
		m.Truncated += tr.Truncated
		if tr.Stopped {
			m.StoppedTracks++
		}
		for _, s := range tr.Samples {
			m.TotalBytes += int64(s.Sample.Size)
			if s.EndNS() > endNS {
				endNS = s.EndNS()
			}
		}
	}
	m.DurationNS = endNS
	return m
}

// Derive computes a feasible configuration or explains why the constraints
// cannot be met together.
func Derive(idx *scan.Index, rep *repair.Report, lim Limits, m Measurement) *Config {
	if lim.MaxKbps <= 0 || lim.BudgetMS <= 0 || lim.TargetCoverage <= 0 || lim.TargetCoverage > 1 {
		return &Config{Feasible: false, InfeasibleReason: fmt.Sprintf(
			"invalid limits: coverage=%.3f (want 0<coverage<=1) max_kbps=%d (want >0) budget_ms=%d (want >0)",
			lim.TargetCoverage, lim.MaxKbps, lim.BudgetMS)}
	}
	cfg := &Config{Measurement: m}

	durationSec := float64(m.DurationNS) / float64(model.NanoPerSecond)
	if m.Samples == 0 || durationSec <= 0 {
		cfg.Feasible = false
		cfg.InfeasibleReason = "no usable samples: duration is zero"
		cfg.Rationale = append(cfg.Rationale, Rationale{
			Item: "samples", Measured: fmt.Sprintf("%d", m.Samples),
			Constraint: "samples>0", Decision: "infeasible",
		})
		return cfg
	}

	achievableCoverage := 0.0
	if m.Samples > 0 {
		achievableCoverage = float64(m.UsableSamples) / float64(m.Samples)
	}
	cfg.Coverage = math.Min(achievableCoverage, lim.TargetCoverage)
	cfg.Rationale = append(cfg.Rationale, Rationale{
		Item:       "coverage",
		Measured:   fmt.Sprintf("%d/%d usable samples = %.4f", m.UsableSamples, m.Samples, achievableCoverage),
		Constraint: fmt.Sprintf("target >= %.4f", lim.TargetCoverage),
		Decision:   fmt.Sprintf("use %.4f", cfg.Coverage),
	})

	sourceKbps := float64(m.TotalBytes) * 8 / durationSec / 1000
	wantKbps := int(math.Ceil(sourceKbps * lim.TargetCoverage))
	if wantKbps < 1 {
		wantKbps = 1
	}
	cfg.Kbps = wantKbps
	cfg.Rationale = append(cfg.Rationale, Rationale{
		Item:       "source_bitrate",
		Measured:   fmt.Sprintf("%.1f kbps over %.3f s (%d bytes)", sourceKbps, durationSec, m.TotalBytes),
		Constraint: fmt.Sprintf("output <= %d kbps", lim.MaxKbps),
		Decision:   fmt.Sprintf("requested %d kbps at target coverage", wantKbps),
	})
	if cfg.Kbps > lim.MaxKbps {
		cfg.Kbps = lim.MaxKbps
		achieved := math.Min(1, float64(cfg.Kbps)/sourceKbps)
		cfg.Rationale[len(cfg.Rationale)-1].Decision = fmt.Sprintf("clamped to %d kbps (coverage %.4f)", cfg.Kbps, achieved)
		if achieved < lim.TargetCoverage {
			cfg.Feasible = false
			cfg.InfeasibleReason = fmt.Sprintf(
				"bitrate: source needs %.1f kbps for coverage %.4f but max is %d kbps (reaches %.4f)",
				sourceKbps, lim.TargetCoverage, lim.MaxKbps, achieved)
		}
	}

	cfg.Allocations = allocate(idx, rep, m, cfg.Kbps)
	cfg.BudgetMS = estimateBudgetMS(m, lim.BudgetMS)
	measuredTime := m.ScanRepairTime.Round(time.Microsecond).String()
	if m.ScanRepairTime <= 0 {
		measuredTime = "not measured (dry run)"
	}
	cfg.Rationale = append(cfg.Rationale, Rationale{
		Item:       "processing_time",
		Measured:   fmt.Sprintf("scan+repair %s for %d samples, %d transitions", measuredTime, m.Samples, m.Transitions),
		Constraint: fmt.Sprintf("budget <= %d ms", lim.BudgetMS),
		Decision:   fmt.Sprintf("deterministic model estimates %d ms", cfg.BudgetMS),
	})

	if cfg.Coverage < lim.TargetCoverage && cfg.InfeasibleReason == "" {
		cfg.Feasible = false
		cfg.InfeasibleReason = fmt.Sprintf(
			"coverage: only %.4f of samples are deliverable (%d stopped tracks, %d truncated samples), target %.4f",
			cfg.Coverage, m.StoppedTracks, m.Truncated, lim.TargetCoverage)
	}
	if cfg.BudgetMS > lim.BudgetMS && cfg.InfeasibleReason == "" {
		cfg.Feasible = false
		cfg.InfeasibleReason = fmt.Sprintf("time: estimated %d ms exceeds budget %d ms", cfg.BudgetMS, lim.BudgetMS)
	}
	if cfg.InfeasibleReason == "" {
		cfg.Feasible = true
	}
	return cfg
}

// estimateBudgetMS is deterministic: it applies a fixed per-sample cost model
// plus a per-transition cost, so the same inputs always derive the same
// configuration (a requirement for checkpoint and manifest digests).
func estimateBudgetMS(m Measurement, limitMS int) int {
	const perSampleNS = 20_000 // 20 µs of hashing, indexing and write cost
	const perTransitionNS = 50_000
	estMS := int(math.Ceil((float64(m.Samples)*perSampleNS + float64(m.Transitions)*perTransitionNS) / 1e6))
	if estMS < 1 {
		estMS = 1
	}
	_ = limitMS
	return estMS
}

func allocate(idx *scan.Index, rep *repair.Report, m Measurement, kbps int) []Allocation {
	type weight struct {
		track int
		kind  string
		w     int
		bytes int64
		samps int
	}
	var ws []weight
	for i := range rep.Tracks {
		tr := &rep.Tracks[i]
		if len(tr.Samples) == 0 {
			continue
		}
		w, bytes := 1, int64(0)
		if tr.Kind == "video" {
			w, bytes = 3, 0
		}
		for _, s := range tr.Samples {
			bytes += int64(s.Sample.Size)
		}
		ws = append(ws, weight{track: tr.ID, kind: tr.Kind, w: w, bytes: bytes, samps: len(tr.Samples)})
	}
	sort.Slice(ws, func(i, j int) bool { return ws[i].track < ws[j].track })
	totalW := 0
	for _, w := range ws {
		totalW += w.w
	}
	allocs := make([]Allocation, 0, len(ws))
	assigned := 0
	for i, w := range ws {
		share := kbps * w.w / totalW
		if i == len(ws)-1 {
			share = kbps - assigned
		}
		assigned += share
		allocs = append(allocs, Allocation{
			Track: w.track, Kind: w.kind, Weight: w.w, Kbps: share,
			MeasuredKbps: float64(w.bytes) * 8 / math.Max(1e-9, float64(m.DurationNS)/1e9) / 1000,
			Reason:       fmt.Sprintf("weight %d/%d of %d kbps by kind=%s and %d samples", w.w, totalW, kbps, w.kind, w.samps),
		})
	}
	return allocs
}
