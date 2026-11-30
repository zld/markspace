package batch

import (
	"fmt"
	"io"

	merrors "rtrepair/internal/errors"
	"rtrepair/internal/index"
	"rtrepair/internal/model"
	"rtrepair/internal/mp4"
)

// RunOptions controls one rebuild invocation.
type RunOptions struct {
	IndexPath        string
	ChunkSize        int
	ReorderWindow    int
	AACSamples       int
	Resume           bool
	StopAfterCheckpt int // >0: interrupt after this many checkpoints in this run
}

// RunResult summarizes a completed or interrupted run.
type RunResult struct {
	Build         *BuildResult
	Store         *index.Store
	ChunksWritten int // chunks written during this invocation
	ResumedChunks int // already-committed chunks verified on resume
	Interrupted   bool
	TotalEntries  uint32
}

// Runner executes one rebuild over an events reader and an MP4 scan.
type Runner struct {
	opts RunOptions
}

// NewRunner constructs a runner with the given options.
func NewRunner(opts RunOptions) *Runner {
	if opts.ChunkSize <= 0 {
		opts.ChunkSize = 16
	}
	if opts.ReorderWindow <= 0 {
		opts.ReorderWindow = 64
	}
	if opts.AACSamples <= 0 {
		opts.AACSamples = 1024
	}
	return &Runner{opts: opts}
}

// Execute builds the timeline and writes (or resumes) the chunked index.
func (r *Runner) Execute(events io.Reader, eventsSource string, scan *mp4.Scan) (*RunResult, error) {
	build, err := Build(events, eventsSource, r.opts.ReorderWindow, r.opts.AACSamples, scan)
	if err != nil {
		return nil, err
	}
	entries := toIndexEntries(build.Entries)

	var store *index.Store
	var startChunk int
	var resumed int

	if r.opts.Resume {
		store, err = index.Open(r.opts.IndexPath)
		if err != nil {
			return nil, err
		}
		ver, verr := store.VerifyCommitted()
		if verr != nil {
			store.Close()
			return nil, verr
		}
		// Keep the longest good prefix; truncate at the first bad chunk so
		// only corrupt/uncommitted work is recomputed.
		good := len(ver)
		for i, v := range ver {
			if !v.OK {
				good = i
				break
			}
		}
		if good < len(ver) {
			if err := store.TruncateToChunks(good); err != nil {
				store.Close()
				return nil, err
			}
		}
		resumed = good
		startChunk = good
	} else {
		store, err = index.Create(r.opts.IndexPath, r.opts.ChunkSize)
		if err != nil {
			return nil, err
		}
	}

	written, interrupted, err := r.writeChunks(store, entries, startChunk)
	result := &RunResult{
		Build:         build,
		Store:         store,
		ChunksWritten: written,
		ResumedChunks: resumed,
		Interrupted:   interrupted,
		TotalEntries:  store.TotalEntries(),
	}
	if err != nil {
		return result, err
	}
	// An explicit checkpoint interrupt takes precedence so its saved work is
	// signalled with exit 4 even when the input also contained corrupt records.
	if interrupted {
		return result, merrors.New(merrors.StageBatch, merrors.ReasonInterrupted,
			r.opts.IndexPath, -1, "interrupted after checkpoint limit; checkpoint saved")
	}
	// Corrupt input is never fatal to processing: valid entries are indexed,
	// but the run reports exit 2 and names the structured problems.
	if corrupt := buildCorruption(build); corrupt != nil {
		return result, corrupt
	}
	return result, nil
}

// buildCorruption returns a structured corrupt-input error when the event log
// had malformed records or the media trace had invalid fragments.
func buildCorruption(b *BuildResult) error {
	count := len(b.Stats.IngestErrors)
	if b.Scan != nil {
		count += len(b.Scan.Problems)
	}
	if count == 0 {
		return nil
	}
	return merrors.New(merrors.StageBatch, merrors.ReasonMalformedLine,
		"input", -1, fmt.Sprintf("%d corrupt record(s)/fragment(s); valid results retained", count))
}

// writeChunks emits entries starting at chunk startChunk, honoring the
// per-invocation checkpoint interruption limit.
func (r *Runner) writeChunks(store *index.Store, entries []index.Entry, startChunk int) (int, bool, error) {
	written := 0
	// Entries belonging to already-committed chunks are skipped.
	skip := startChunk * r.opts.ChunkSize
	if skip > len(entries) {
		skip = len(entries)
	}
	rest := entries[skip:]

	for len(rest) > 0 {
		n := r.opts.ChunkSize
		if n > len(rest) {
			n = len(rest)
		}
		if _, err := store.WriteChunk(rest[:n]); err != nil {
			return written, false, err
		}
		written++
		rest = rest[n:]
		if r.opts.StopAfterCheckpt > 0 && written >= r.opts.StopAfterCheckpt {
			return written, true, nil
		}
	}
	return written, false, nil
}

// toIndexEntries converts repaired timeline entries into index wire entries,
// carrying every rational time and original offset without rounding.
func toIndexEntries(ts []model.TimelineEntry) []index.Entry {
	out := make([]index.Entry, len(ts))
	for i, e := range ts {
		out[i] = index.Entry{
			OrderIndex:     uint32(e.OrderIndex),
			ExtendedSeq:    e.ExtendedSeq,
			RTPTimestamp:   e.RTPTimestamp,
			Source:         e.Source,
			Codec:          string(e.Codec),
			ClockRate:      e.ClockRate,
			EventOffset:    e.EventOffset,
			EventLine:      int32(e.EventLine),
			PlayStartNum:   e.PlayStart.Num(),
			PlayStartDen:   e.PlayStart.Den(),
			PlayDurNum:     e.PlayDuration.Num(),
			PlayDurDen:     e.PlayDuration.Den(),
			BoundaryReason: string(e.BoundaryReason),
			GapBefore:      e.GapBefore,
			Payload:        append([]byte(nil), e.Payload...),
			MP4MoofOffset:  e.MP4MoofOffset,
			Keyframe:       e.Keyframe,
		}
	}
	return out
}
