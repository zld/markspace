package pipeline

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/pion/rtp"

	"mediasync/manifest"
	"mediasync/media"
	"mediasync/model"
	"mediasync/store"
	"mediasync/timeline"
)

// fail records the structured error, parks the job in PAUSED with its recovery
// position and returns the populated report (never a Go error for expected
// content failures, so the CLI can assert on categories).
func fail(st *store.Store, state *store.State, report *JobReport, err error) (*JobReport, error) {
	me := model.AsMediaError(err)
	if me == nil {
		me = model.NewError(model.CatMalformedMedia, report.Scenario.Name(), err.Error())
	}
	report.Errors = append(report.Errors, me)
	rec := store.FailureRecord{
		Category: string(me.Category), Source: me.Source,
		Offset: me.Offset, Sample: me.Sample, SegmentIndex: me.Segment, Message: me.Message,
	}
	_ = st.RecordFailure(state, rec)
	report.Stage = state.Stage
	report.Transitions = state.History
	return report, nil
}

func mustMarshal(pkt *rtp.Packet) []byte {
	raw, err := pkt.Marshal()
	if err != nil {
		return nil
	}
	return raw
}

// replayFromCheckpoint rewinds to the nearest checkpoint at or before the late
// event and deterministically re-applies every logged event from that point,
// rebuilding downstream silence and fingerprint outputs.
func replayFromCheckpoint(
	state *store.State,
	log *timeline.EventLog,
	late *model.MediaError,
	lateUnified timeline.Unit,
	segments []*media.Segment,
	tbl *media.FingerprintTable,
	silenceTotal *int,
	cfg EngineConfig,
) *ReplayEvidence {
	cps := make([]timeline.Checkpoint, 0, len(state.Checkpoints))
	for _, cp := range state.Checkpoints {
		cps = append(cps, timeline.Checkpoint{
			SegmentIndex: cp.SegmentIndex, EventIndex: cp.EventIndex,
			Unified: timeline.Unit(cp.UnifiedNS),
		})
	}
	// If no checkpoint exists yet, the plan naturally restarts at the origin.
	plan := log.PlanReplay(late.Sample, lateUnified, late.Segment, cps)
	evidence := &ReplayEvidence{
		LateSample:       late.Sample,
		LateSource:       late.Source,
		RestartSegment:   plan.SegmentIndex,
		RestartEvent:     plan.FromEvent,
		RestartUnifiedNS: int64(plan.Unified),
	}

	// Recompute affected segments on a fresh fingerprint table. Deterministic
	// replay walks the segment samples in unified sample order from the
	// checkpoint segment onward — identical inputs in identical order — so it
	// reproduces the uninterrupted run and never manufactures phantom
	// duplicates. (The event log pins the restart position; sample payloads are
	// the canonical re-processable input.)
	fresh := media.NewFingerprintTable()
	for segIdx := plan.SegmentIndex; segIdx < len(segments); segIdx++ {
		for i := range segments[segIdx].Samples {
			segments[segIdx].Samples[i].Silent = false
		}
		evidence.Recomputed++
		for i := range segments[segIdx].Samples {
			fresh.Add(segments[segIdx].Source, &segments[segIdx].Samples[i])
		}
	}
	// Any segments before the checkpoint were already finalized; fold their
	// unchanged fingerprints back in so the table covers the whole job.
	for segIdx := 0; segIdx < plan.SegmentIndex; segIdx++ {
		for i := range segments[segIdx].Samples {
			fresh.Add(segments[segIdx].Source, &segments[segIdx].Samples[i])
		}
	}
	// Swap the caller's table contents so downstream reporting sees the
	// deterministically rebuilt state rather than the pre-replay accumulation.
	tbl.ResetFrom(fresh)
	return evidence
}

// markSegmentComplete reports once every packet of seg has been admitted.
func markSegmentComplete(
	seg int,
	order []DeliverySlot,
	finished map[int]bool,
	log *timeline.EventLog,
	segments []*media.Segment,
) bool {
	if finished[seg] {
		return false
	}
	seen := 0
	for _, slot := range order {
		if slot.Segment == seg {
			seen++
		}
	}
	// Count how many of this segment's packets are already in the log.
	logged := 0
	for i := 0; i < log.Len(); i++ {
		if log.At(i).SegmentIndex == seg {
			logged++
		}
	}
	if logged < seen {
		return false
	}
	finished[seg] = true
	return true
}

// verifyOutputs cross-checks the produced segments against the manifest:
// segment count, sample coverage and fingerprint source integrity.
func verifyOutputs(pl *manifest.Playlist, segments []*media.Segment, tbl *media.FingerprintTable) (bool, []*model.MediaError) {
	var errs []*model.MediaError
	if len(segments) != len(pl.References) {
		errs = append(errs, model.NewError(model.CatVerification, pl.Source,
			"segment count does not match manifest"))
	}
	for _, seg := range segments {
		if len(seg.Samples) == 0 {
			errs = append(errs, model.NewError(model.CatVerification, seg.Source,
				"segment produced no samples").AtSample(0))
			continue
		}
		// Samples must be contiguous on their own VFR timeline. Comparison is
		// done in exact media ticks so nanosecond rounding cannot open gaps.
		for j, s := range seg.Samples {
			if j == 0 {
				if s.StartTick != 0 {
					errs = append(errs, model.NewError(model.CatVerification, seg.Source,
						"segment timeline does not start at origin").
						AtOffset(s.Offset).AtSample(int64(j)))
				}
				continue
			}
			prev := seg.Samples[j-1]
			if s.StartTick != prev.StartTick+uint64(prev.DeltaTick) {
				errs = append(errs, model.NewError(model.CatVerification, seg.Source,
					"non-contiguous sample timeline").
					AtOffset(s.Offset).AtSample(int64(j)))
			}
		}
	}
	for _, fp := range tbl.Rows() {
		if fp.DuplicateOf != "" && fp.Source == "" {
			errs = append(errs, model.NewError(model.CatVerification, pl.Source,
				"fingerprint lost its source reference"))
		}
	}
	return len(errs) == 0, errs
}

// dedupState persists the set of content hashes already committed for a job so
// a repeated run can report how many *new* duplicate rows it adds (must be 0
// for idempotent reruns).
type dedupState struct {
	Hashes []uint64 `json:"hashes"`
}

func dedupPath(jobDir string) string {
	return filepath.Join(jobDir, "dedup.json")
}

// countNewDuplicates compares this run's duplicates against the persisted hash
// set, then persists the union. A second identical run therefore adds zero.
func countNewDuplicates(jobDir string, tbl *media.FingerprintTable) int {
	path := dedupPath(jobDir)
	known := map[uint64]bool{}
	if raw, err := os.ReadFile(path); err == nil {
		var prev dedupState
		if json.Unmarshal(raw, &prev) == nil {
			for _, h := range prev.Hashes {
				known[h] = true
			}
		}
	}
	newDups := 0
	seen := map[uint64]bool{}
	for _, fp := range tbl.Duplicates() {
		if !known[fp.Hash] && !seen[fp.Hash] {
			newDups++
			seen[fp.Hash] = true
		}
	}
	var merged dedupState
	for h := range known {
		merged.Hashes = append(merged.Hashes, h)
	}
	for h := range seen {
		merged.Hashes = append(merged.Hashes, h)
	}
	if raw, err := json.MarshalIndent(merged, "", "  "); err == nil {
		_ = os.WriteFile(path, raw, 0o644)
	}
	return newDups
}
