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

// PipelineStats counters accumulated while consuming one event log.
type PipelineStats struct {
	Records      uint64
	Packets      uint64
	Duplicates   uint64
	Late         uint64
	Gaps         uint64
	Wraps        uint64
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
	var ordinal uint64
	emit := func(p *model.PacketRecord) {
		tl.Packet(p, ordinal, p.ExtSeq)
		st.Packets++
		ordinal++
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

		switch ev.Kind {
		case model.KindRTP:
			res := re.Push(ev.Packet)
			if res.Wrap != nil {
				st.Wraps++
			}
			switch res.Outcome {
			case rtp.OutcomeDuplicate:
				st.Duplicates++
			case rtp.OutcomeLate:
				st.Late++
			}
			for _, g := range res.NewGaps {
				tl.AddGap(g)
				st.Gaps++
			}
			for _, p := range res.Emitted {
				emit(p)
			}
		case model.KindSourceSwitch:
			tl.Boundary(merrors.ReasonSourceSwitch, ev.Source, ev.Offset, int64(st.Records))
		case model.KindClockRewind:
			tl.Boundary(merrors.ReasonClockRewind, ev.Source, ev.Offset, int64(st.Records))
		}
	}

	flushed, gaps := re.Flush()
	for _, g := range gaps {
		tl.AddGap(g)
		st.Gaps++
	}
	for _, p := range flushed {
		emit(p)
	}

	entries, bounds := tl.Finish()
	st.Boundaries = bounds
	st.Duplicates += re.Duplicates()
	st.Late += re.Late()

	applyAlignment(entries, keyframeByOrder, moofByOrder)
	return &BuildResult{Entries: entries, Boundaries: bounds, Scan: scan, Stats: st}, nil
}
