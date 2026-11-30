// Package planner evaluates candidate encoding parameters against a target
// bitrate, a quality floor and a processing budget, and refuses explicitly
// when the budget cannot be met rather than silently degrading.
package planner

import (
	"encoding/json"
	"fmt"

	"github.com/zld/rtx/internal/clock"
)

// Quality floor: the fraction of source payload bytes that must be carried.
// The pipeline never drops payload, so this is a guard against future
// downsizing knobs, not a live trade-off.
const MinPayloadRetention = 1.0

// MaxBitrateErrorPct is the tolerated deviation from the target bitrate.
const MaxBitrateErrorPct = 5.0

// Params are the resolved parameters for a run.
type Params struct {
	TargetBPS    int64  `json:"target_bps"`
	BudgetMS     int64  `json:"budget_ms"`
	PayloadType  uint8  `json:"payload_type"`
	SSRC         uint32 `json:"ssrc"`
	ClockRate    uint32 `json:"clock_rate"`
	PacketizeMS  int64  `json:"packetize_ms"`
	Concurrency  int    `json:"concurrency"`
	MaxPacketLen int    `json:"max_packet_len"`
}

// Request is the user-facing input before validation.
type Request struct {
	TargetBPS   int64
	BudgetMS    int64
	Concurrency int
}

// Limits bound parameter choices.
type Limits struct {
	MinTargetBPS   int64
	MaxTargetBPS   int64
	MinBudgetMS    int64
	MaxBudgetMS    int64
	MaxConcurrency int
}

// DefaultLimits returns conservative bounds.
func DefaultLimits() Limits {
	return Limits{
		MinTargetBPS:   8_000,
		MaxTargetBPS:   10_000_000,
		MinBudgetMS:    50,
		MaxBudgetMS:    600_000,
		MaxConcurrency: 8,
	}
}

// Input summarises the asset the plan must cover.
type Input struct {
	Samples      int
	PayloadBytes int64
	DurationNS   int64
	NetBytes     int64 // payload + RTP/transport overhead the plan will add
}

// Estimate is the planner's arithmetic for one candidate.
type Estimate struct {
	Params Params `json:"params"`
	// RequiredBPS is the bitrate the actual payload implies.
	RequiredBPS int64 `json:"required_bps"`
	// EffectiveBPS is the bitrate after packing overhead and the chosen
	// packetised send layout.
	EffectiveBPS int64 `json:"effective_bps"`
	// EstimatedMS is the wall-clock work estimate at the chosen concurrency.
	EstimatedMS int64 `json:"estimated_ms"`
	// PayloadRetention is the fraction of source payload bytes carried.
	PayloadRetention float64 `json:"payload_retention"`
	// BitrateErrorPct is (effective - target) / target * 100.
	BitrateErrorPct float64 `json:"bitrate_error_pct"`
	// Acceptable is true when every constraint passes.
	Acceptable bool `json:"acceptable"`
	// Violations lists failed constraints, most severe first.
	Violations []string `json:"violations,omitempty"`
}

// Plan is the chosen candidate plus reasoning.
type Plan struct {
	Estimate
	// Rejected holds candidates that were considered but failed.
	Rejected []Estimate `json:"rejected,omitempty"`
}

// ParamsKey is a stable fingerprint of the parameters that affect artifacts.
func (p Params) ParamsKey() string {
	b, _ := json.Marshal(struct {
		Target int64  `json:"target_bps"`
		PT     uint8  `json:"pt"`
		SSRC   uint32 `json:"ssrc"`
		Clock  uint32 `json:"clock_rate"`
		Packet int64  `json:"packetize_ms"`
		MaxLen int    `json:"max_packet_len"`
	}{p.TargetBPS, p.PayloadType, p.SSRC, p.ClockRate, p.PacketizeMS, p.MaxPacketLen})
	return fmt.Sprintf("%x", b)
}

// Evaluate returns the best acceptable candidate, or a refusal error that
// names the constraint which could not be met.
func Evaluate(req Request, in Input, limits Limits) (*Plan, error) {
	if err := validate(req, limits); err != nil {
		return nil, err
	}
	if in.DurationNS <= 0 || in.Samples <= 0 || in.PayloadBytes <= 0 {
		return nil, &clock.Error{Kind: clock.ErrEmpty, Sample: -1, Offset: in.DurationNS,
			Detail: "planner: asset has no payload or duration"}
	}
	concurrency := req.Concurrency
	if concurrency <= 0 {
		concurrency = 2
	}
	if concurrency > limits.MaxConcurrency {
		concurrency = limits.MaxConcurrency
	}

	// Overhead model: 12-byte RTP header plus a 4-byte length frame per
	// packet, matching the on-disk trace exactly. Payload is never dropped,
	// so retention is constant.
	const perPacketOverhead = 16
	overhead := perPacketOverhead * int64(in.Samples)
	effective := in.PayloadBytes + overhead
	effectiveBPS := bps(effective, in.DurationNS)
	requiredBPS := bps(in.PayloadBytes, in.DurationNS)

	// Work estimate: reading + per-sample packetisation cost, divided by
	// concurrency. 4000 samples/ms single-threaded is a conservative
	// in-memory figure; the estimate exists to reject budgets that cannot
	// possibly finish, not to be a performance claim.
	workMS := (int64(in.Samples) + int64(in.PayloadBytes)/4096) / 4
	if workMS < 1 {
		workMS = 1
	}
	workMS = (workMS + int64(concurrency) - 1) / int64(concurrency)

	errPct := 0.0
	if req.TargetBPS > 0 {
		errPct = float64(effectiveBPS-req.TargetBPS) / float64(req.TargetBPS) * 100
	}
	est := Estimate{
		Params: Params{
			TargetBPS:    req.TargetBPS,
			BudgetMS:     req.BudgetMS,
			PayloadType:  96,
			SSRC:         0x52435452, // "RCTR"
			ClockRate:    90000,
			PacketizeMS:  20,
			Concurrency:  concurrency,
			MaxPacketLen: 1200,
		},
		RequiredBPS:      requiredBPS,
		EffectiveBPS:     effectiveBPS,
		EstimatedMS:      workMS,
		PayloadRetention: 1.0,
		BitrateErrorPct:  errPct,
	}

	// Target is a ceiling: the actual payload must fit under it within the
	// error budget. A target below the payload's real bitrate cannot be met
	// without dropping payload, which we refuse to do.
	if errPct > MaxBitrateErrorPct {
		est.Violations = append(est.Violations,
			fmt.Sprintf("target bitrate %d bps too low: payload needs %d bps (%.2f%% over, limit %.1f%%)",
				req.TargetBPS, effectiveBPS, errPct, MaxBitrateErrorPct))
	}
	if workMS > req.BudgetMS {
		est.Violations = append(est.Violations,
			fmt.Sprintf("processing budget %d ms insufficient: estimated %d ms at concurrency %d",
				req.BudgetMS, workMS, concurrency))
	}
	est.Acceptable = len(est.Violations) == 0
	if !est.Acceptable {
		return &Plan{Estimate: est}, &clock.Error{Kind: clock.ErrLimit, Sample: -1, Offset: req.TargetBPS,
			Detail: "planner refused: " + joinViolations(est.Violations)}
	}
	return &Plan{Estimate: est}, nil
}

func bps(nbytes, durationNS int64) int64 {
	if durationNS <= 0 || nbytes <= 0 {
		return 0
	}
	return nbytes * 8 * int64(clock.NanosPerSecond) / durationNS
}

func validate(req Request, l Limits) error {
	switch {
	case req.TargetBPS < l.MinTargetBPS || req.TargetBPS > l.MaxTargetBPS:
		return invalid(fmt.Sprintf("target-bps %d outside [%d,%d]", req.TargetBPS, l.MinTargetBPS, l.MaxTargetBPS))
	case req.BudgetMS < l.MinBudgetMS || req.BudgetMS > l.MaxBudgetMS:
		return invalid(fmt.Sprintf("budget-ms %d outside [%d,%d]", req.BudgetMS, l.MinBudgetMS, l.MaxBudgetMS))
	case req.Concurrency < 0 || req.Concurrency > l.MaxConcurrency:
		return invalid(fmt.Sprintf("concurrency %d outside [0,%d]", req.Concurrency, l.MaxConcurrency))
	}
	return nil
}

func invalid(detail string) error {
	return &clock.Error{Kind: clock.ErrLimit, Sample: -1, Offset: 0, Detail: "invalid argument: " + detail}
}

func joinViolations(v []string) string {
	out := ""
	for i, s := range v {
		if i > 0 {
			out += "; "
		}
		out += s
	}
	return out
}
