package app

import (
	"os"
	"path/filepath"

	"mediavault/internal/archive"
	"mediavault/internal/clock"
	"mediavault/internal/index"
	"mediavault/internal/verify"
)

// buildOrLoadManifest returns a manifest sized for every block,
// pre-filled from a previous run's manifest when one exists. Earlier
// committed blocks are therefore preserved across resumes.
func buildOrLoadManifest(cfg Config, sampleID string, ix *index.Index) *archive.Manifest {
	m := &archive.Manifest{
		SampleID:    sampleID,
		TotalFrames: ix.TotalFrames,
		BlockFrames: ix.BlockFrames,
		Format: archive.Format{
			SampleRate:    ix.Format.SampleRate,
			Channels:      ix.Format.Channels,
			BitsPerSample: ix.Format.BitsPerSample,
			FrameSize:     ix.Format.FrameSize,
		},
		Blocks: make([]archive.BlockEntry, len(ix.Blocks)),
	}
	if existing, err := archive.ReadManifest(cfg.WorkDir); err == nil && existing.SampleID == sampleID {
		for i, e := range existing.Blocks {
			if i < len(m.Blocks) {
				m.Blocks[i] = e
			}
		}
	}
	return m
}

func finalize(cfg Config, sampleID string, ix *index.Index, mappings []clock.Mapping,
	tasks []blockTask, limit int, firstErr *StableError, isResume bool) RunOutcome {

	// Reassemble the full block sequence, preserving blocks committed
	// by an earlier attempt via the pre-loaded manifest.
	manifest := buildOrLoadManifest(cfg, sampleID, ix)
	report := &verify.Report{SampleID: sampleID}
	for _, t := range tasks {
		if t.failCode == "" {
			manifest.Blocks[t.block.Index] = t.entry
		} else {
			manifest.Blocks[t.block.Index] = archive.BlockEntry{
				Index:         t.block.Index,
				SHA256:        t.item.SHA256,
				StartSample:   t.block.StartSample,
				EndSample:     t.block.EndSample,
				SourceOffset:  t.block.ByteOffset,
				SourceLength:  t.block.Length,
				ArchiveOffset: t.item.ArchiveOffset,
				Status:        archive.StatusCorrupt,
				FailureCode:   t.failCode,
				FailureOffset: t.block.ByteOffset,
			}
		}
	}

	interrupted := limit < len(ix.Blocks)
	outcome := writeArtifacts(cfg, manifest, report, mappings, tasks, interrupted, firstErr)
	outcome.Resumed = isResume
	return outcome
}

// writeArtifacts writes the manifest, a checkpoint when interrupted, a
// receipt when complete, and one verification row per processed block.
func writeArtifacts(cfg Config, manifest *archive.Manifest, report *verify.Report,
	mappings []clock.Mapping, tasks []blockTask, interrupted bool, firstErr *StableError) RunOutcome {

	var delivered int64
	report.EventMappings = len(mappings)
	for _, mp := range mappings {
		if mp.ErrorSamples.Num == 0 {
			report.ZeroErrorMaps++
		}
	}
	for _, t := range tasks {
		e := manifest.Blocks[t.block.Index]
		item := verify.Item{
			SampleID:         manifest.SampleID,
			BlockIndex:       t.block.Index,
			SourceSamples:    [2]int64{e.StartSample, e.EndSample},
			OutputSamples:    [2]int64{e.StartSample, e.EndSample},
			TimeErrorSamples: eventResidual(mappings, e.StartSample, e.EndSample),
			ByteOffset:       e.SourceOffset,
			ArchiveOffset:    e.ArchiveOffset,
			FailureCode:      e.FailureCode,
			SHA256:           e.SHA256,
			Status:           e.Status,
		}
		report.Add(item)
		if e.Status == archive.StatusCommitted {
			delivered += e.ArchiveLength
		}
	}
	// The delivered volume is measured from committed blocks and
	// compared to the target without dropping or degrading any block.
	report.SetVolume(delivered, cfg.VolumeTargetBytes)
	if err := report.Finalize(); err != nil {
		return fatal(err)
	}
	if err := archive.WriteManifest(cfg.WorkDir, manifest); err != nil {
		return fatal(err)
	}

	out := RunOutcome{Report: report, Manifest: manifest, FirstError: firstErr}
	if interrupted {
		cp := &archive.Checkpoint{
			SampleID:       manifest.SampleID,
			NextBlockIndex: nextPending(manifest),
			TotalBlocks:    len(manifest.Blocks),
			BudgetBlocks:   cfg.BudgetBlocks,
			Interrupted:    true,
		}
		for _, e := range manifest.Blocks {
			if e.Status == archive.StatusCommitted {
				cp.CommittedDigests = append(cp.CommittedDigests, e.SHA256)
			}
		}
		if err := archive.SaveCheckpoint(cfg.WorkDir, cp); err != nil {
			return fatal(err)
		}
		out.ExitCode = ExitInterrupted
		return out
	}

	// Complete run: clear any stale checkpoint and issue the receipt.
	removeCheckpoint(cfg.WorkDir)
	if err := archive.WriteReceipt(cfg.WorkDir, manifest); err != nil {
		return fatal(err)
	}
	if err := archive.VerifyReceipt(cfg.WorkDir, manifest); err != nil {
		if be, ok := err.(*archive.BlockError); ok {
			return RunOutcome{ExitCode: ExitFatal,
				FirstError: &StableError{Code: be.Code, Offset: be.Offset}, Report: report, Manifest: manifest}
		}
		return fatal(err)
	}
	// Input corruption that was isolated and salvaged still makes the
	// run a corrupt-input outcome (exit 2); the healthy blocks remain
	// readable and were committed above.
	if firstErr != nil {
		out.ExitCode = ExitCorruptInput
	} else {
		out.ExitCode = ExitOK
	}
	return out
}

// nextPending returns the first block index that is not committed.
func nextPending(m *archive.Manifest) int {
	for i, e := range m.Blocks {
		if e.Status != archive.StatusCommitted {
			return i
		}
	}
	return len(m.Blocks)
}

// eventResidual returns the clock residual of an event whose mapped
// sample lies inside [start,end); a block without an event has zero.
func eventResidual(mappings []clock.Mapping, start, end int64) clock.Rational {
	for _, mp := range mappings {
		if mp.Sample >= start && mp.Sample < end {
			return mp.ErrorSamples
		}
	}
	return clock.Rational{Num: 0, Den: 1}
}

func fatal(err error) RunOutcome {
	if err == nil {
		return RunOutcome{ExitCode: ExitFatal}
	}
	return RunOutcome{ExitCode: ExitFatal, FirstError: &StableError{Code: "FATAL", Offset: 0}}
}

// removeCheckpoint deletes a resumable checkpoint once the archive is
// complete, so a later run starts fresh rather than pretending to
// resume.
func removeCheckpoint(workDir string) {
	_ = os.Remove(filepath.Join(workDir, archive.CheckpointName))
}
