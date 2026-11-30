// Package app orchestrates the three subsystems — WAV ingest with
// clock mapping, fingerprinting with block indexing, and archive
// commit with recovery — into one resumable run driven by the CLI.
package app

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"mediavault/internal/archive"
	"mediavault/internal/clock"
	"mediavault/internal/fingerprint"
	"mediavault/internal/index"
	"mediavault/internal/rtpevent"
	"mediavault/internal/verify"
	"mediavault/internal/wav"
)

// Exit codes follow the acceptance contract.
const (
	ExitOK           = 0
	ExitCorruptInput = 2
	ExitInterrupted  = 3
	ExitFatal        = 1
)

// Config controls one run.
type Config struct {
	WorkDir        string
	Workers        int
	QueueCap       int
	BudgetBlocks   int
	InterruptAfter int
	BlockFrames    int
	// VolumeTargetBytes, when positive, is reported against the
	// delivered volume. The target never relaxes a quality gate or
	// drops a block; an overshoot is reported truthfully.
	VolumeTargetBytes int64
}

// StableError is a code plus the first failing byte offset.
type StableError struct {
	Code   string
	Offset int64
}

func (e *StableError) Error() string { return fmt.Sprintf("%s@%d", e.Code, e.Offset) }

// blockTask bundles everything one worker produces for a block.
type blockTask struct {
	block    index.Block
	fp       fingerprint.Fingerprint
	entry    archive.BlockEntry
	item     verify.Item
	failCode string
}

// prepare opens the WAV, maps every event through the shared clock
// mapper and builds the block index. A partial-frame tail is reported
// but the usable frames are kept; structural damage is fatal input.
func prepare(wavPath, rtpPath string, blockFrames int) (*wav.Reader, *index.Index, *clock.Mapper, []clock.Mapping, *StableError) {
	fr, err := wav.Open(wavPath)
	var firstErr *StableError
	if err != nil {
		we, ok := err.(*wav.Error)
		if !ok {
			return nil, nil, nil, nil, &StableError{Code: "IO_ERROR", Offset: 0}
		}
		if we.Code != wav.ErrPartialFrame || fr == nil {
			return nil, nil, nil, nil, &StableError{Code: we.Code, Offset: we.Offset}
		}
		firstErr = &StableError{Code: we.Code, Offset: we.Offset}
	}
	ix, err := index.Build(fr, blockFrames)
	if err != nil {
		fr.Close()
		ce := err.(*clock.Error)
		return nil, nil, nil, nil, &StableError{Code: ce.Code, Offset: ce.Offset}
	}
	mapper := &clock.Mapper{SampleRate: uint64(fr.Format.SampleRate), TotalFrames: ix.TotalFrames}

	events, err := rtpevent.ReadFile(rtpPath)
	if err != nil {
		fr.Close()
		if ce, ok := err.(*clock.Error); ok {
			return nil, nil, nil, nil, &StableError{Code: ce.Code, Offset: ce.Offset}
		}
		return nil, nil, nil, nil, &StableError{Code: "RTP_ERROR", Offset: 0}
	}
	mappings := make([]clock.Mapping, 0, len(events))
	for _, ev := range events {
		m, merr := mapper.MapEvent(ev.ID, ev.Seq, ev.Offset, ev.Time)
		if merr != nil {
			fr.Close()
			ce := merr.(*clock.Error)
			return nil, nil, nil, nil, &StableError{Code: ce.Code, Offset: ce.Offset}
		}
		mappings = append(mappings, m)
	}
	return fr, ix, mapper, mappings, firstErr
}

// processBlock reads one block, fingerprints it, atomically commits
// the payload and builds both a manifest entry and a report item.
// Failures are isolated on the task, not returned as Go errors.
func processBlock(workDir, sampleID string, ix *index.Index, fr *wav.Reader, blk index.Block, archiveOffset int64) blockTask {
	item := verify.Item{
		SampleID:      sampleID,
		BlockIndex:    blk.Index,
		SourceSamples: [2]int64{blk.StartSample, blk.EndSample},
		OutputSamples: [2]int64{blk.StartSample, blk.EndSample},
		ByteOffset:    blk.ByteOffset,
		ArchiveOffset: archiveOffset,
	}
	t := blockTask{block: blk, item: item}
	payload, err := fr.ReadFrames(blk.StartSample, blk.EndSample)
	if err != nil {
		return t.fail(wav.ErrRangeOutOfBounds, item)
	}
	fp, err := fingerprint.Hash(ix.Format, payload)
	if err != nil {
		return t.fail(fingerprint.ErrEmptyBlock, item)
	}
	_, size, werr := archive.WriteBlock(workDir, fp.SHA256, payload)
	if werr != nil {
		code := archive.ErrBlockCorrupt
		if be, ok := werr.(*archive.BlockError); ok {
			code = be.Code
		}
		item.SHA256 = fp.SHA256
		return t.fail(code, item)
	}
	t.fp = fp
	item.SHA256 = fp.SHA256
	item.Status = archive.StatusCommitted
	t.item = item
	t.entry = archive.BlockEntry{
		Index:         blk.Index,
		SHA256:        fp.SHA256,
		StartSample:   blk.StartSample,
		EndSample:     blk.EndSample,
		SourceOffset:  blk.ByteOffset,
		SourceLength:  blk.Length,
		ArchiveOffset: archiveOffset,
		ArchiveLength: size,
		Status:        archive.StatusCommitted,
	}
	return t
}

func (t blockTask) fail(code string, item verify.Item) blockTask {
	t.failCode = code
	item.FailureCode = code
	item.Status = archive.StatusCorrupt
	t.item = item
	return t
}

func payloadSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func ensureDir(d string) error {
	return os.MkdirAll(filepath.Join(d, archive.BlocksDir), 0o755)
}
