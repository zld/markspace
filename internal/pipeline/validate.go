package pipeline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"mediarepair/internal/model"
	"mediarepair/internal/store"
	"mediarepair/internal/timeline"
	"mediarepair/internal/verify"
)

// validateStage runs cross-representation and duration checks. A failed
// check fails the task and blocks commit.
func validateStage(ctx *Context) ([]byte, error) {
	// transform output is the direct input; parse output is re-read from
	// the parse artifact for manifest data.
	var to TransformOutput
	if err := json.Unmarshal(ctx.Input, &to); err != nil {
		return nil, &model.Error{Stage: model.StageValidate, Reason: "corrupt transform artifact", Err: err}
	}
	var po ParseOutput
	parseData, err := readArtifact(ctx.TaskDir, model.StageParse)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(parseData, &po); err != nil {
		return nil, &model.Error{Stage: model.StageValidate, Reason: "corrupt parse artifact", Err: err}
	}
	tracks := make([]timeline.RepairedTrack, 0, len(to.Tracks))
	for _, t := range to.Tracks {
		rt := timeline.RepairedTrack{
			TrackID: t.TrackID, Source: t.Source,
			Base: fromJSON(t.Base).Base,
		}
		// Strip the per-segment "#index" suffix to recover the
		// representation id used for grouping.
		if i := strings.LastIndex(rt.TrackID, "#"); i >= 0 {
			rt.TrackID = rt.TrackID[:i]
		}
		for _, s := range t.Samples {
			rt.Samples = append(rt.Samples, timeline.RepairedSample{
				RawDTS: fromJSON(s.RawDTS), RawPTS: fromJSON(s.RawPTS),
				DTS: fromJSON(s.DTS), PTS: fromJSON(s.PTS),
				Position: s.Position, Index: s.Index,
			})
		}
		tracks = append(tracks, rt)
	}
	// Exclude the reference clock track from manifest checks.
	mediaTracks := tracks[:0]
	for _, t := range tracks {
		if t.TrackID == "refclk" {
			continue
		}
		mediaTracks = append(mediaTracks, t)
	}
	trep := &timeline.Report{Jumps: to.Jumps, Unverifiable: to.Unverifiable}
	rep, err := verify.Verify(po.Manifest, mediaTracks, trep)
	if err != nil {
		return nil, err
	}
	// Repair records for the report.
	for _, r := range to.Repairs {
		trep.Repairs = append(trep.Repairs, timeline.Repair{TrackID: r.TrackID, Kind: r.Kind})
	}
	out, err := json.Marshal(rep)
	if err != nil {
		return nil, err
	}
	if rep.Failed() {
		return out, &model.Error{Stage: model.StageValidate, File: ctx.ManifestPath,
			Reason: "validation failed: " + failedChecks(rep)}
	}
	return out, nil
}

func failedChecks(rep *verify.Report) string {
	s := ""
	for _, c := range rep.Checks {
		if !c.Pass {
			if s != "" {
				s += "; "
			}
			s += c.Name + " (" + c.Detail + ")"
		}
	}
	return s
}

// commitStage writes the final manifest atomically. It only runs after
// validate passed, so an unverified manifest is never committed.
func commitStage(ctx *Context) ([]byte, error) {
	var to TransformOutput
	tdata, err := readArtifact(ctx.TaskDir, model.StageTransform)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(tdata, &to); err != nil {
		return nil, &model.Error{Stage: model.StageCommit, Reason: "corrupt transform artifact", Err: err}
	}
	fm := FinalManifest{Source: ctx.ManifestPath, Repairs: to.Repairs}
	for _, t := range to.Tracks {
		if t.TrackID == "refclk" || len(t.Samples) == 0 {
			continue
		}
		fm.Segments = append(fm.Segments, FinalSegment{
			TrackID: t.TrackID,
			Source:  t.Source,
			Start:   t.Samples[0].DTS,
			End:     t.Samples[len(t.Samples)-1].DTS,
		})
	}
	out, err := json.MarshalIndent(fm, "", "  ")
	if err != nil {
		return nil, err
	}
	finalPath := filepath.Join(ctx.TaskDir, "output", filepath.Base(ctx.ManifestPath)+".final.json")
	if err := store.WriteAtomic(finalPath, out); err != nil {
		return nil, err
	}
	return out, nil
}

func readArtifact(taskDir string, stage model.Stage) ([]byte, error) {
	p := filepath.Join(taskDir, "artifacts", string(stage)+".json")
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, &model.Error{Stage: stage, File: p, Reason: "missing stage artifact", Err: err}
	}
	return data, nil
}
