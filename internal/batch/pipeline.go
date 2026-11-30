// Package batch orchestrates the full offline rebuild: ingest, reordering,
// timeline repair, MP4 alignment and chunked indexing, with checkpoints and
// recovery. Valid results are retained when fragments fail; a repeated run
// over the same input reproduces identical mappings, entries and hashes.
package batch

import (
	"io"

	merrors "rtrepair/internal/errors"
	"rtrepair/internal/ingest"
	"rtrepair/internal/model"
	"rtrepair/internal/mp4"
	"rtrepair/internal/repair"
	"rtrepair/internal/rtp"
)

// EventDetail keeps the original offset of a notable packet-level event so
// boundary-sample output can trace each count back to the raw record.
type EventDetail struct {
	Offset      int64
	ExtendedSeq uint64
	Line        int
}

// PipelineStats counters accumulated while consuming one event log.
type PipelineStats struct {
	Records      uint64
	Packets      uint64
	Duplicates   uint64
	Late         uint64
	Gaps         uint64
	Wraps        uint64
	GapDetails   []EventDetail
	WrapDetails  []EventDetail
	DupDetails   []EventDetail
	IngestErrors []*merrors.Error
	Boundaries   []model.Boundary
}

// BuildResult is the fully repaired timeline plus MP4 alignment and counters.
type BuildResult struct {
	Entries    []model.TimelineEntry
	Boundaries []model.Boundary
	Scan       *mp4.Scan
	Stats      PipelineStats
}

// Build runs ingest through timeline repair and aligns MP4 keyframe/fragment
// metadata onto the repaired entries. It never fails on individual corrupt
// records: they are counted in Stats.IngestErrors or Scan.Problems.
func Build(events io.Reader, eventsSource string, reorderWindow, aacSamples int, scan *mp4.Scan) (*BuildResult, error) {
	tl := repair.New(repair.Config{AACSamplesPerFrame: uint32(aacSamples)})
	re := rtp.NewReorderer(reorderWindow)
	st := PipelineStats{}

	// keyframeByOrder marks timeline order indices backed by an MP4 sync sample.
	keyframeByOrder, moofByOrder := buildAlignment(scan)

	reader := ingest.NewReader(events, eventsSource)
	// recordOrdinal is the global arrival order over every successfully read
	// record; packets and boundaries share it so boundary expiry comparisons
	// use one consistent numbering regardless of reorder buffering.
	var recordOrdinal uint64
	emit := func(p *model.PacketRecord) {
		tl.Packet(p, p.ArrivalOrdinal, p.ExtSeq)
		st.Packets++
	}

	for {
		ev, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			me, ok := err.(*merrors.Error)
			if !ok {
				st.IngestErrors = append(st.IngestErrors,
					merrors.New(merrors.StageIngest, merrors.ReasonIO, eventsSource, -1, err.Error()))
				continue
			}
			st.IngestErrors = append(st.IngestErrors, me)
			if me.Reason == merrors.ReasonIO {
				return nil, err
			}
			continue
		}
		st.Records++
		recordOrdinal++

		switch ev.Kind {
		case model.KindRTP:
			ev.Packet.ArrivalOrdinal = recordOrdinal
			res := re.Push(ev.Packet)
			if res.Wrap != nil {
				st.Wraps++
				st.WrapDetails = append(st.WrapDetails, EventDetail{
					Offset: res.Wrap.Offset, ExtendedSeq: ev.Packet.ExtSeq, Line: ev.Packet.Line,
				})
			}
			switch res.Outcome {
			case rtp.OutcomeDuplicate:
				st.DupDetails = append(st.DupDetails, EventDetail{
					Offset: ev.Packet.Offset, ExtendedSeq: ev.Packet.ExtSeq, Line: ev.Packet.Line,
				})
			case rtp.OutcomeLate:
				st.Late++
			}
			for _, g := range res.NewGaps {
				tl.AddGap(g)
				st.Gaps++
				st.GapDetails = append(st.GapDetails, EventDetail{
					Offset: g.AtOffset, ExtendedSeq: g.ExtendedSeq,
				})
			}
			for _, p := range res.Emitted {
				emit(p)
			}
		case model.KindSourceSwitch:
			tl.Boundary(merrors.ReasonSourceSwitch, ev.Source, ev.Offset, int64(recordOrdinal))
		case model.KindClockRewind:
			tl.Boundary(merrors.ReasonClockRewind, ev.Source, ev.Offset, int64(recordOrdinal))
		}
	}

	flushed, gaps := re.Flush()
	for _, g := range gaps {
		tl.AddGap(g)
		st.Gaps++
		st.GapDetails = append(st.GapDetails, EventDetail{
			Offset: g.AtOffset, ExtendedSeq: g.ExtendedSeq,
		})
	}
	for _, p := range flushed {
		emit(p)
	}

	entries, bounds := tl.Finish()
	st.Boundaries = bounds
	// Counters come from the reorderer's single source of truth; the per-event
	// slices above only retain traceback details, so no double counting occurs.
	st.Duplicates = re.Duplicates()
	st.Wraps = re.Wraps()
	if st.Late == 0 {
		st.Late = re.Late()
	} else {
		st.Late += re.Late()
	}
	// Gaps were counted as they were finalized; keep the reorderer total as
	// the authoritative count and detail entries as the traceback list.
	st.Gaps = re.Gaps()

	applyAlignment(entries, keyframeByOrder, moofByOrder)
	return &BuildResult{Entries: entries, Boundaries: bounds, Scan: scan, Stats: st}, nil
}
