package pipeline

import (
	"path/filepath"
	"strings"

	"mediasync/manifest"
	"mediasync/media"
	"mediasync/model"
	"mediasync/store"
	"mediasync/timeline"
)

// EngineConfig parameterizes one processing run.
type EngineConfig struct {
	ClockRate     uint32
	WindowNS      int64 // watermark reorder window
	SilenceThresh byte
	SilenceWindow int // minimum silent samples for an interval
	WrapSpan      uint64
	MaxJumpTicks  uint32
}

// DefaultEngineConfig returns the fixture-matching configuration.
func DefaultEngineConfig() EngineConfig {
	return EngineConfig{
		ClockRate:     ClockRate,
		WindowNS:      5_000_000, // 5ms reorder window
		SilenceThresh: 0,
		SilenceWindow: 2,
		WrapSpan:      1 << 32,
		MaxJumpTicks:  100_000,
	}
}

// JobReport is the verifiable outcome of processing one scenario.
type JobReport struct {
	Scenario        Scenario
	Stage           store.Stage
	Transitions     []store.Transition
	SegmentCount    int
	SilenceCount    int
	FingerprintRows int
	DuplicateTotal  int
	NewDuplicates   int // duplicates added by this specific run
	Errors          []*model.MediaError
	Replay          *ReplayEvidence
	VerificationOK  bool
}

// ReplayEvidence records a deterministic replay triggered by a late event.
type ReplayEvidence struct {
	LateSample       int64
	LateSource       string
	RestartSegment   int
	RestartEvent     int
	RestartUnifiedNS int64
	Recomputed       int // number of segments rebuilt downstream
}

// Process runs the full kernel for one scenario directory and returns its
// report. Corrupt inputs produce error records without committing.
func Process(jobDir string, sc Scenario, order []DeliverySlot, cfg EngineConfig, st *store.Store) (*JobReport, error) {
	report := &JobReport{Scenario: sc}
	// The late-wrap fixture runs a 16-bit modular RTP clock; narrow the clock
	// span and the discontinuity bound to match its domain.
	if sc == ScenLateWrap {
		cfg.WrapSpan = 1 << 16
		cfg.MaxJumpTicks = 1 << 15
	}
	// Resume support: a previous run's state file means this is a rerun. Reset
	// the stage/checkpoint machinery to NEW and recompute deterministically;
	// the cross-run dedup memory lives outside this state and is preserved.
	var state *store.State
	var err error
	if _, lerr := st.Load(string(sc)); lerr == nil {
		state, err = st.ResetForRerun(string(sc))
		if err != nil {
			return nil, err
		}
	} else {
		state, err = st.Init(string(sc))
		if err != nil {
			return nil, err
		}
	}
	manifestPath := filepath.Join(jobDir, "manifest.m3u8")

	// Stage NEW -> INDEXED: parse and validate the manifest.
	pl, perr := manifest.ParseHLS(manifestPath)
	if perr != nil {
		return fail(st, state, report, perr)
	}
	if me := pl.CheckExistence(); me != nil {
		return fail(st, state, report, me)
	}
	report.SegmentCount = len(pl.References)
	if err := st.Transition(state, store.StageIndexed, "manifest indexed"); err != nil {
		return nil, err
	}

	// Pre-parse every segment; media corruption is collected, not repaired.
	segments := make([]*media.Segment, len(pl.References))
	rtpStreams := make([]*media.RTPStream, len(pl.References))
	for i, ref := range pl.References {
		seg, serr := media.ParseMP4(ref.FilePath)
		if serr != nil {
			return fail(st, state, report, serr)
		}
		segments[i] = seg
		rtpPath := trimExt(ref.FilePath) + ".rtp"
		stream, rerr := media.ReadRTPStream(rtpPath)
		if rerr != nil {
			return fail(st, state, report, rerr)
		}
		rtpStreams[i] = stream
	}

	if err := st.Transition(state, store.StageRunning, "processing segments"); err != nil {
		return nil, err
	}

	// One continuous clock across segments, chained on the unified timeline.
	clock := timeline.NewClock(timeline.ClockConfig{
		ClockRate:     cfg.ClockRate,
		MaxJump:       cfg.MaxJumpTicks,
		WrapSpan:      cfg.WrapSpan,
		SegmentSource: manifestPath,
	})
	wm := timeline.NewWatermark(cfg.WindowNS)
	eventLog := timeline.NewEventLog()
	fpTable := media.NewFingerprintTable()
	var silenceTotal int
	finishedSegments := map[int]bool{}

	// Feed events in the recorded (possibly re-ordered) delivery sequence.
	var (
		lateErr     *model.MediaError
		lateUnified timeline.Unit
	)
	for _, slot := range order {
		pkt := rtpStreams[slot.Segment].Packets[slot.Packet]
		clock.CfgSegment(slot.Segment, pl.References[slot.Segment].URI)
		ev, cerr := clock.Process(pkt, int64(slot.Packet))
		if cerr != nil {
			return fail(st, state, report, cerr)
		}
		// The event is logged before admission so replay can re-process it.
		eventLog.Append(slot.Segment, int64(slot.Packet), ev.Unified, mustMarshal(pkt))
		if oerr := wm.Observe(ev); oerr != nil {
			me := model.AsMediaError(oerr)
			me.Source = pl.References[slot.Segment].URI
			me.Sample = int64(slot.Packet)
			me.Segment = slot.Segment
			lateErr = me
			lateUnified = ev.Unified
			break
		}
		for _, ready := range wm.Drain() {
			applySample(segments[ready.SegmentIndex], fpTable, &silenceTotal, ready)
		}
		// Record a checkpoint whenever a whole segment's packets have been
		// admitted to the timeline.
		if markSegmentComplete(slot.Segment, order, finishedSegments, eventLog, segments) {
			if err := st.AddCheckpoint(state, store.Checkpoint{
				SegmentIndex: slot.Segment,
				EventIndex:   eventLog.Len(),
				UnifiedNS:    segmentEndNS(segments[slot.Segment]),
			}); err != nil {
				return nil, err
			}
		}
	}

	if lateErr != nil {
		// Before rewinding, checkpoint every segment whose packets are all in
		// the log. The late segment itself stays unfinished, so the nearest
		// finalized boundary becomes the deterministic replay position.
		for segIdx := range segments {
			if markSegmentComplete(segIdx, order, finishedSegments, eventLog, segments) {
				if err := st.AddCheckpoint(state, store.Checkpoint{
					SegmentIndex: segIdx,
					EventIndex:   eventLog.Len(),
					UnifiedNS:    segmentEndNS(segments[segIdx]),
				}); err != nil {
					return nil, err
				}
			}
		}
		// RUNNING -> REPLAYING: rewind to the nearest checkpoint and rebuild.
		if err := st.Transition(state, store.StageReplaying, "late event replay"); err != nil {
			return nil, err
		}
		evidence := replayFromCheckpoint(state, eventLog, lateErr, lateUnified,
			segments, fpTable, &silenceTotal, cfg)
		report.Replay = evidence
		if err := st.Transition(state, store.StageRunning, "replay complete"); err != nil {
			return nil, err
		}
	}

	// Flush any events still inside the reorder window. This is skipped after
	// a replay: the replay rebuild already covered every sample, and flushing
	// the pre-replay buffer would add them a second time.
	if lateErr == nil {
		for _, ready := range wm.Flush() {
			applySample(segments[ready.SegmentIndex], fpTable, &silenceTotal, ready)
		}
	}

	// Segment-boundary checkpoints plus silence intervals per segment.
	for i, seg := range segments {
		intervals := media.DetectSilence(seg, media.SilenceConfig{
			Threshold:        cfg.SilenceThresh,
			MinWindowSamples: cfg.SilenceWindow,
		})
		silenceTotal += len(intervals)
		if err := st.AddCheckpoint(state, store.Checkpoint{
			SegmentIndex: i,
			EventIndex:   eventLog.Len(),
			UnifiedNS:    segmentEndNS(seg),
		}); err != nil {
			return nil, err
		}
	}

	report.SilenceCount = silenceTotal
	report.FingerprintRows = len(fpTable.Rows())
	report.DuplicateTotal = fpTable.DuplicateCount()
	report.NewDuplicates = countNewDuplicates(jobDir, fpTable)

	// Verification must pass before COMMITTED.
	ok, verrs := verifyOutputs(pl, segments, fpTable)
	report.Errors = append(report.Errors, verrs...)
	report.VerificationOK = ok
	if !ok {
		return fail(st, state, report, verrs[0])
	}
	if err := st.Transition(state, store.StageCommitted, "verified"); err != nil {
		return nil, err
	}
	report.Stage = state.Stage
	report.Transitions = state.History
	return report, nil
}

func applySample(seg *media.Segment, tbl *media.FingerprintTable, silence *int, ev *timeline.PacketEvent) {
	if int(ev.SampleIndex) >= len(seg.Samples) {
		return
	}
	s := &seg.Samples[ev.SampleIndex]
	tbl.Add(seg.Source, s)
}

func segmentEndNS(seg *media.Segment) int64 {
	if len(seg.Samples) == 0 {
		return 0
	}
	last := seg.Samples[len(seg.Samples)-1]
	return last.StartNS + last.DeltaNS
}

func trimExt(path string) string {
	if dot := strings.LastIndexByte(path, '.'); dot > strings.LastIndexByte(path, filepath.Separator) {
		return path[:dot]
	}
	return path
}
