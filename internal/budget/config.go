// Package budget turns measured candidate metrics into an explainable
// conversion configuration. Decision order is fixed: the quality gate is
// enforced first, then the processing budget, then the delivery-size budget.
// A candidate that cannot satisfy the gate within budget fails with a stable
// error and no configuration is emitted, so no untrusted output is produced.
package budget

import (
	"fmt"
	"sort"
	"strings"

	"mediapipeline/internal/model"
)

// Gate is the quantifiable quality contract, all tolerances in milliseconds
// except the recovery rate which is a 0..1 fraction.
type Gate struct {
	MaxAVSyncMS     float64
	MaxBoundaryMS   float64
	MinRecoveryRate float64
	MaxP95LatencyMS float64
}

// Budget caps processing time (nanoseconds) and delivery size (bytes).
type Budget struct {
	MaxProcessingNS  int64
	MaxDeliveryBytes int64
}

// Quality is the measured quality surface of one candidate configuration.
type Quality struct {
	AVSyncMS     float64
	BoundaryMS   float64
	LossRecovery float64
	P95LatencyMS float64
}

// Candidate is one selectable configuration with its predicted cost.
type Candidate struct {
	Name          string
	BitrateKbps   int
	Quality       Quality
	ProcessingNS  int64
	DeliveryBytes int64
}

// Decision is the output of Decide: exactly one of Selected or Err is set.
type Decision struct {
	Selected *Candidate        `json:"selected,omitempty"`
	Reason   string            `json:"config_reason"`
	Err      *model.MediaError `json:"-"`
}

// GateFailures returns the human-readable list of gate violations.
func (g Gate) failures(q Quality) []string {
	var out []string
	if q.AVSyncMS > g.MaxAVSyncMS {
		out = append(out, fmt.Sprintf("av_sync_ms=%.3f>%.3f", q.AVSyncMS, g.MaxAVSyncMS))
	}
	if q.BoundaryMS > g.MaxBoundaryMS {
		out = append(out, fmt.Sprintf("boundary_ms=%.3f>%.3f", q.BoundaryMS, g.MaxBoundaryMS))
	}
	if q.LossRecovery < g.MinRecoveryRate {
		out = append(out, fmt.Sprintf("loss_recovery=%.4f<%.4f", q.LossRecovery, g.MinRecoveryRate))
	}
	if q.P95LatencyMS > g.MaxP95LatencyMS {
		out = append(out, fmt.Sprintf("p95_latency_ms=%.3f>%.3f", q.P95LatencyMS, g.MaxP95LatencyMS))
	}
	return out
}

// Decide applies the fixed priority order and returns an explainable choice.
func Decide(gate Gate, b Budget, candidates []Candidate) Decision {
	if len(candidates) == 0 {
		return Decision{Err: model.NewError(model.CodeQualityGateFailed, "", -1, "no candidate configurations supplied")}
	}
	cands := append([]Candidate(nil), candidates...)
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].Name < cands[j].Name })

	var passQuality []Candidate
	for _, c := range cands {
		if len(gate.failures(c.Quality)) == 0 {
			passQuality = append(passQuality, c)
		}
	}
	if len(passQuality) == 0 {
		best := cands[0]
		return Decision{
			Err: model.NewError(model.CodeQualityGateFailed, "", -1,
				"no candidate meets the quality gate; closest=%s failures=[%s]",
				best.Name, strings.Join(gate.failures(best.Quality), ",")),
		}
	}

	var passProcessing []Candidate
	for _, c := range passQuality {
		if c.ProcessingNS <= b.MaxProcessingNS {
			passProcessing = append(passProcessing, c)
		}
	}
	if len(passProcessing) == 0 {
		c := passQuality[0]
		return Decision{
			Err: model.NewError(model.CodeBudgetExceeded, "", -1,
				"quality-passing candidate %s needs processing %dns over budget %dns",
				c.Name, c.ProcessingNS, b.MaxProcessingNS),
		}
	}

	var passDelivery []Candidate
	for _, c := range passProcessing {
		if c.DeliveryBytes <= b.MaxDeliveryBytes {
			passDelivery = append(passDelivery, c)
		}
	}
	if len(passDelivery) == 0 {
		c := passProcessing[0]
		return Decision{
			Err: model.NewError(model.CodeBudgetExceeded, "", -1,
				"candidate %s delivery %d bytes over size budget %d",
				c.Name, c.DeliveryBytes, b.MaxDeliveryBytes),
		}
	}

	// All remaining candidates satisfy every constraint. Quality has
	// priority: pick the best quality score, breaking ties toward the
	// smallest delivery and then the least processing.
	sel := passDelivery[0]
	for _, c := range passDelivery[1:] {
		if better(c, sel) {
			sel = c
		}
	}
	return Decision{
		Selected: &sel,
		Reason: fmt.Sprintf(
			"gate(av_sync<=%.1fms,boundary<=%.1fms,recovery>=%.2f,p95<%.0fms)+processing<=%dns+delivery<=%dbytes:selected %s@%dkbps",
			gate.MaxAVSyncMS, gate.MaxBoundaryMS, gate.MinRecoveryRate, gate.MaxP95LatencyMS,
			b.MaxProcessingNS, b.MaxDeliveryBytes, sel.Name, sel.BitrateKbps),
	}
}

// better ranks candidates by quality first, then delivery size, then cost.
func better(a, z Candidate) bool {
	if qa, qz := qualityScore(a.Quality), qualityScore(z.Quality); qa != qz {
		return qa > qz
	}
	if a.DeliveryBytes != z.DeliveryBytes {
		return a.DeliveryBytes < z.DeliveryBytes
	}
	return a.ProcessingNS < z.ProcessingNS
}

// qualityScore is a deterministic ordinal: higher is better. Recovery and
// sync dominate, matching the gate's ordering.
func qualityScore(q Quality) float64 {
	return q.LossRecovery*1000 - q.AVSyncMS - q.BoundaryMS - q.P95LatencyMS/1000
}
