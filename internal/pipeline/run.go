// Package pipeline wires every subsystem together: fixture generation,
// container parsing, metadata resolution, per-rendition recovery, shared-clock
// fan-in, budgeted configuration and final verification with a digest.
package pipeline

import (
	"mediapipeline/internal/budget"
	"mediapipeline/internal/clock"
	"mediapipeline/internal/fixture"
	"mediapipeline/internal/merge"
	"mediapipeline/internal/meta"
	"mediapipeline/internal/model"
	mp4p "mediapipeline/internal/mp4"
	"mediapipeline/internal/mxf"
	"mediapipeline/internal/rendition"
	"mediapipeline/internal/verify"
)

// Config controls one pipeline run.
type Config struct {
	Seed      int64
	Scenarios []fixture.Scenario
	Gate      budget.Gate
	Budget    budget.Budget
}

// ScenarioResult is the full outcome for one generated scenario.
type ScenarioResult struct {
	Scenario     string                 `json:"scenario"`
	OK           bool                   `json:"ok"`
	Report       *verify.BoundaryReport `json:"report"`
	FailedLayers []string               `json:"failed_layers,omitempty"`
	// retained inputs enable isolated reruns without regenerating peers.
	layers []rendition.Layer
	shared *clock.Clock
}

// RunResult aggregates every scenario and the whole-run digest.
type RunResult struct {
	Seed    int64             `json:"seed"`
	AllOK   bool              `json:"all_ok"`
	Results []*ScenarioResult `json:"results"`
	Digest  string            `json:"digest"`
}

// DefaultGate returns the acceptance thresholds from the specification.
func DefaultGate() budget.Gate {
	return budget.Gate{
		MaxAVSyncMS:     1,
		MaxBoundaryMS:   1,
		MinRecoveryRate: 1,
		MaxP95LatencyMS: 2000,
	}
}

// DefaultBudget gives generous but finite caps.
func DefaultBudget() budget.Budget {
	return budget.Budget{MaxProcessingNS: 5_000_000_000, MaxDeliveryBytes: 50_000_000}
}

// Run executes every scenario and returns a deterministic aggregate.
func Run(cfg Config) (*RunResult, error) {
	out := &RunResult{Seed: cfg.Seed, AllOK: true}
	for _, sc := range cfg.Scenarios {
		sr := runScenario(cfg, sc)
		if !sr.OK {
			out.AllOK = false
		}
		out.Results = append(out.Results, sr)
	}
	digest, err := digestResults(out)
	if err != nil {
		return nil, err
	}
	out.Digest = digest
	return out, nil
}

// runScenario drives one scenario through all stages.
func runScenario(cfg Config, sc fixture.Scenario) *ScenarioResult {
	gen := fixture.NewGenerator(cfg.Seed)
	spec := gen.Build(cfg.Seed, sc)
	sr := &ScenarioResult{Scenario: string(sc), OK: true, shared: clock.NewClock(0, spec.Cutpoints, 30_000_000)}

	var trackErrs []*model.MediaError
	// Stage 1: container parsing.
	if f, perr := mp4p.Parse(spec.MP4); perr != nil {
		sr.OK = false
		trackErrs = append(trackErrs, perr)
	} else {
		// Stage 2: metadata resolution (crop/color legality).
		report := meta.Resolve(f.Tracks)
		trackErrs = append(trackErrs, report.Errors...)
	}
	if _, mxfErrs := mxf.DecodeTrack(spec.MXF); len(mxfErrs) > 0 {
		sr.OK = false
		trackErrs = append(trackErrs, mxfErrs...)
	}
	if len(trackErrs) > 0 {
		sr.OK = false
	}

	// Stage 3: independent per-rendition recovery.
	layers := buildLayers(spec)
	sr.layers = layers
	recovered := rendition.FanOut(sr.shared, layers)
	recoveryByLayer := map[string]float64{}
	var candidates []budget.Candidate
	var views []merge.LayerView
	var worstP95 float64
	for _, name := range rendition.SortedNames(recovered) {
		r := recovered[name]
		recoveryByLayer[name] = r.Metrics.LossRecovery
		if r.Metrics.P95LatencyMS > worstP95 {
			worstP95 = r.Metrics.P95LatencyMS
		}
		if !r.OK {
			sr.OK = false
			sr.FailedLayers = append(sr.FailedLayers, name)
		}
		// Conflicting duplicates are isolated, but still reported so the
		// run explains every anomaly with its arrival position.
		trackErrs = append(trackErrs, r.Recover.ConflictErrors...)
		views = append(views, toView(name, spec, r))
		candidates = append(candidates, budget.Candidate{
			Name: name, BitrateKbps: bitrateFor(name),
			Quality: budget.Quality{
				LossRecovery: r.Metrics.LossRecovery,
				P95LatencyMS: r.Metrics.P95LatencyMS,
			},
			ProcessingNS:  int64(r.Metrics.PacketCount) * 1_000_000,
			DeliveryBytes: int64(r.Metrics.PacketCount) * 1200,
		})
	}

	// Stage 4: shared-clock fan-in boundary verification.
	align := merge.FanIn(sr.shared, views)
	if !align.OK {
		sr.OK = false
		for _, be := range align.BoundaryErrors {
			trackErrs = append(trackErrs, be.Err)
		}
	}

	// Stage 5: AV sync from the two recovered timelines.
	avSync := avSync(views)
	for i := range candidates {
		candidates[i].Quality.AVSyncMS = avSync
		candidates[i].Quality.BoundaryMS = align.MaxDriftMS
	}

	// Stage 6: budgeted, explainable configuration decision.
	decision := budget.Decide(cfg.Gate, cfg.Budget, candidates)
	reason := decision.Reason
	if decision.Err != nil {
		sr.OK = false
		trackErrs = append(trackErrs, decision.Err)
		reason = decision.Err.Error()
	}

	// Stage 7: aggregate and digest.
	sr.Report = verify.Aggregate(avSync, align.MaxDriftMS, worstP95,
		recoveryByLayer, reason, trackErrs)
	dg, _ := verify.Digest(sr.Report)
	sr.Report.Digest = dg
	return sr
}

// RerunLayer re-runs a single failed rendition deterministically.
func (sr *ScenarioResult) RerunLayer(name string) *rendition.Result {
	for _, l := range sr.layers {
		if l.Name == name {
			return rendition.RunLayer(l)
		}
	}
	return nil
}
