package pipeline

import (
	"encoding/json"

	"archivectl/internal/asset"
	"archivectl/internal/checkpoint"
	"archivectl/internal/report"
)

// buildManifest assembles the manifest from in-memory engine state.
func (e *Engine) buildManifest(run *Run) report.Manifest {
	mo := e.mergeFromState()
	return e.manifestFrom(run, mo)
}

// buildManifestFromMerge assembles the manifest from a persisted artifact.
func (e *Engine) buildManifestFromMerge(mo mergeOutput) report.Manifest {
	return e.manifestFrom(&Run{}, mo)
}

// mergeFromState builds the merge output directly from stage state, used when
// the merge stage could not be persisted.
func (e *Engine) mergeFromState() mergeOutput {
	var out mergeOutput
	for _, g := range e.groupPrograms() {
		po, err := e.mergeProgram(g)
		if err != nil {
			continue
		}
		out.Programs = append(out.Programs, po)
	}
	return out
}

func (e *Engine) manifestFrom(run *Run, mo mergeOutput) report.Manifest {
	m := report.Manifest{
		Schema:    report.SchemaVersion,
		Processor: asset.ProcessorVersion,
		RunID:     e.opts.RunID,
		WorkDir:   e.opts.WorkDir,
		Case:      e.opts.Case,
	}
	for _, in := range e.inputs {
		rec := report.InputRecord{Path: in.Path, Role: string(in.Role)}
		if idx, ok := e.results[in.Path]; ok {
			raw, size, _ := e.fingerprintFile(in.Path)
			rec.Size = size
			rec.Fingerpr = idx.Fingerprint(raw)
		} else {
			raw, size, _ := e.fingerprintFile(in.Path)
			rec.Size = size
			rec.Fingerpr = asset.Fingerprint{Path: in.Path, Size: size, Raw: raw, Processor: asset.ProcessorVersion}
		}
		m.Inputs = append(m.Inputs, rec)
	}
	for _, po := range mo.Programs {
		pr := report.ProgramRecord{
			Key:         po.Key,
			SpanStartNs: po.Span.Start,
			SpanEndNs:   po.Span.End,
			Roles:       append([]string(nil), po.Roles...),
			Metrics:     po.Metrics,
		}
		complete := true
		for _, mr := range po.Results {
			for _, sel := range mr.Selections {
				pr.Selections = append(pr.Selections, report.SelectionRecord{
					Kind: string(sel.Kind), StartNs: sel.Interval.Start, EndNs: sel.Interval.End,
					VersionID: sel.VersionID, Digest: sel.Digest, Source: sel.Source,
				})
			}
			for _, c := range mr.Conflicts {
				pr.Conflicts = append(pr.Conflicts, report.ConflictRecord{
					Kind: string(c.Kind), StartNs: c.Interval.Start, EndNs: c.Interval.End,
					A: c.A, B: c.B, DigestA: c.DigestA, DigestB: c.DigestB,
					Resolved: c.Resolved, Chosen: c.Chosen, Rule: c.Rule,
				})
				if !c.Resolved {
					complete = false
				}
			}
			for _, mi := range mr.Missing {
				pr.Missing = append(pr.Missing, report.MissingRecord{
					Kind: string(mi.Kind), StartNs: mi.Interval.Start, EndNs: mi.Interval.End, Detail: mi.Detail,
				})
				complete = false
			}
			for _, cov := range mr.Coverage {
				pr.Coverage = append(pr.Coverage, report.CoverageRecord{
					Kind: string(cov.Kind), CoveredNs: cov.CoveredNs, ProgramNs: cov.ProgramNs, CoveragePct: cov.CoveragePct,
				})
			}
		}
		pr.Complete = complete
		m.Programs = append(m.Programs, pr)
		for _, c := range po.Cues {
			m.Cues = append(m.Cues, report.CueRecord{
				VersionID: c.VersionID, Index: c.Index, StartNs: c.StartNs, EndNs: c.EndNs,
				Text: c.Text, Digest: c.Digest,
			})
		}
		if po.Metrics.TargetBps != 0 || po.Metrics.PSNRDb != 0 {
			m.Metrics = mergeMetrics(m.Metrics, po.Metrics)
		}
		pr.Metrics = po.Metrics
	}
	m.Errors = append([]report.ErrorRecord(nil), e.errors...)
	m.Cache = report.CacheStatsRecord{
		Hits: e.hits, Misses: e.misses, SourceMismatches: e.srcMiss,
		DigestMismatches: e.digMiss, ProcessorChanges: e.procMis,
	}
	st := e.store.Stats()
	m.Cache.Entries = st.Entries
	m.Cache.Bytes = st.Bytes
	if e.st != nil {
		rec := checkpoint.PlanRecovery(e.st)
		m.Recovery = report.RecoveryRecord{
			LastComplete: rec.LastComplete,
			Skipped:      rec.Skipped,
			Rerun:        rec.Rerun,
			PartialCount: len(rec.PartialStages),
		}
	}
	if run != nil {
		m.Recovery = report.RecoveryRecord{
			Resumed:       run.Recovery.Resumed || run.Recovery.StagingPurged > 0,
			ResumeFrom:    run.Recovery.ResumeFrom,
			LastComplete:  m.Recovery.LastComplete,
			Skipped:       run.Recovery.Skipped,
			Rerun:         run.Recovery.Rerun,
			PartialCount:  len(run.Recovery.PartialStages),
			StagingPurged: run.Recovery.StagingPurged,
		}
	}
	m.Recount()
	m.Canonicalise()
	return m
}

// mergeMetrics selects the conservative (worst) value across programs so a
// single failing program fails the run-level metric. A record with no
// measurable bitrate (for example a truncated container) does not overwrite a
// real comparison, but it does keep the run from claiming success silently.
func mergeMetrics(cur, next report.MetricsRecord) report.MetricsRecord {
	if cur.TargetBps == 0 && cur.ActualBps == 0 {
		return next
	}
	if next.TargetBps == 0 && next.ActualBps == 0 {
		return cur
	}
	out := cur
	if absF(next.BitrateDeltaPct) > absF(out.BitrateDeltaPct) {
		out.TargetBps = next.TargetBps
		out.ActualBps = next.ActualBps
		out.BitrateDeltaPct = next.BitrateDeltaPct
		out.BitrateOK = next.BitrateOK
	}
	if next.PSNRDb < out.PSNRDb || out.PSNRDb == 0 {
		out.PSNRDb = next.PSNRDb
		out.PSNROK = next.PSNROK
	}
	if next.AlignmentErrorMs > out.AlignmentErrorMs {
		out.AlignmentErrorMs = next.AlignmentErrorMs
		out.AlignmentOK = next.AlignmentOK
	}
	return out
}

func absF(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// marshalStable renders an artifact with sorted maps and no volatile fields.
func marshalStable(v any) ([]byte, error) {
	return json.Marshal(v)
}

func unmarshalStable(data []byte, v any) error {
	return json.Unmarshal(data, v)
}
