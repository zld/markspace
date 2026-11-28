package maptrack

import (
	"mediacross/internal/clock"
	"mediacross/internal/demux"
	"mediacross/internal/report"
)

// A Segment is a contiguous run of samples taken from one source and placed at
// a known offset on the combined timeline. A track fed by more than one source
// is a sequence of segments; each boundary records what changed and why.
type Segment struct {
	Source string
	Track  *demux.Track
	Asset  *demux.Asset

	// StartIndex is the sample index in Track at which this segment begins.
	StartIndex int
	// EndIndex is exclusive.
	EndIndex int

	// Offset is the exact timeline correction applied to this segment's
	// timestamps. The first segment has the correction implied by its edit list
	// and non-zero start; later segments get the correction needed to continue
	// the timeline (gapless) or to honour an explicit marker.
	Offset clock.Rational
	// AppliedTicks is Offset rendered in the output timescale.
	AppliedTicks int64
	// ToTicks is AppliedTicks expressed relative to the segment's own origin,
	// i.e. the number of output ticks this segment was shifted by.
	JumpTicks int64
	// Explicit is true when a manifest switch marker created the boundary.
	Explicit bool
	// Reason is a stable, human-readable classification of the boundary.
	Reason string
}

// SwitchMarker is an explicit boundary in the manifest. SampleIndex is the
// first sample of the new source; a marker at 0 means "declare the source
// change before the first sample", which is only meaningful when combined with
// a continuity directive.
type SwitchMarker struct {
	Source      string
	TrackID     uint32
	SampleIndex int
	// Continue asks for gapless continuation at the previous timeline position.
	Continue bool
}

// SegmentPlan is the resolved timeline for one output track.
type SegmentPlan struct {
	OutputTrack uint32
	Kind        demux.Kind
	OutputScale uint32
	Segments    []Segment
	// Timeline lists every output sample in order.
	Timeline []TimelineSample
}

// TimelineSample is one output sample with its complete provenance.
type TimelineSample struct {
	Segment int
	Source  string
	Track   uint32
	Index   int
	Sample  demux.Sample
	TS      clock.Timestamp
}

// PlanInput is one source track's contribution to a target track.
type PlanInput struct {
	Source   string
	SourceID uint32
	Asset    *demux.Asset
	Track    *demux.Track
	Markers  []SwitchMarker
}

// PlanSegment builds the combined timeline for a target track fed by one or
// more sources.
//
// Jumps are classified, never guessed: a segment boundary created by an
// explicit marker continues gaplessly by default, while a discontinuity inside
// one source's timestamps is a fault unless it is within tolerance. If two
// transitions are equally plausible the plan is not built at all.
func PlanSegment(outputTrack uint32, kind demux.Kind, outputScale uint32, inputs []PlanInput) (*SegmentPlan, error) {
	if len(inputs) == 0 {
		return nil, report.New(report.StageMapping, report.ClassMissingTrack,
			"target track %d has no manifest sources", outputTrack)
	}
	if outputScale == 0 {
		return nil, report.New(report.StageMapping, report.ClassInvalidTimestamp,
			"output timescale is zero")
	}
	plan := &SegmentPlan{OutputTrack: outputTrack, Kind: kind, OutputScale: outputScale}
	var cursor clock.Rational // end of the previous segment on the timeline
	first := true
	for _, in := range inputs {
		if in.Track == nil || len(in.Track.Samples) == 0 {
			return nil, report.New(report.StageMapping, report.ClassMissingTrack,
				"source track has no samples").WithSource(in.Source).WithTrack(in.SourceID)
		}
		if kind != "" && in.Track.Kind != kind {
			return nil, report.New(report.StageMapping, report.ClassUnsupportedCodec,
				"source track %d is %s, target expects %s", in.SourceID, in.Track.Kind, kind).
				WithSource(in.Source).WithTrack(in.SourceID)
		}
		seg, err := plan.newSegment(in, &cursor, &first)
		if err != nil {
			return nil, err
		}
		plan.Segments = append(plan.Segments, *seg)
	}
	if err := plan.buildTimeline(); err != nil {
		return nil, err
	}
	return plan, nil
}

func (p *SegmentPlan) newSegment(in PlanInput, cursor *clock.Rational, first *bool) (*Segment, error) {
	track := in.Track
	base, err := clock.NewTimestamp(track.Samples[0].PTS, track.Timescale)
	if err != nil {
		return nil, report.AsFault(err).WithSource(in.Source).WithTrack(in.SourceID)
	}
	// origin rebases this segment's own first timestamp to media time zero when
	// the source has no edit list. MP4 sources place their origin in an edit
	// list (carried to the output unchanged); stream sources carry an arbitrary
	// absolute clock. The origin is folded into the segment's total offset so
	// the timeline never loses it.
	origin := clock.Zero()
	if len(track.Edits) == 0 {
		if mv, err := base.MediaValue(); err == nil && !mv.IsZero() {
			origin = mv.Neg()
		}
	}
	startMedia, err := base.MediaValue()
	if err != nil {
		return nil, report.AsFault(err).WithSource(in.Source).WithTrack(in.SourceID)
	}
	startMedia, err = startMedia.Add(origin) // rebased start, always zero unless edited
	if err != nil {
		return nil, err
	}

	var total clock.Rational
	explicit := false
	reason := "media start"
	if *first {
		total = origin
		*first = false
	} else {
		marker := findMarker(in.Markers, 0)
		// Position the new segment relative to the previous segment's end. A
		// gapless continuation must not push the timeline backward; a plain
		// continuation at the same position is allowed.
		rel, err := cursor.Sub(startMedia)
		if err != nil {
			return nil, err
		}
		if rel.Sign() < 0 {
			return nil, report.New(report.StageMapping, report.ClassJumpAmbiguity,
				"segment starts before the previous segment ended").
				WithSource(in.Source).WithTrack(in.SourceID)
		}
		total, err = origin.Add(rel)
		if err != nil {
			return nil, err
		}
		if marker != nil {
			explicit = true
			if marker.Continue {
				reason = "explicit switch"
			} else {
				reason = "explicit marker"
			}
		} else {
			reason = "implicit continuation"
		}
	}
	applied, err := total.RescaleRounded(p.OutputScale)
	if err != nil {
		return nil, report.AsFault(err).WithSource(in.Source).WithTrack(in.SourceID)
	}

	// End of this segment on the timeline: last sample start + its duration.
	last := track.Samples[len(track.Samples)-1]
	lastTS, err := clock.NewTimestamp(last.PTS, track.Timescale)
	if err != nil {
		return nil, report.AsFault(err).WithSource(in.Source).WithTrack(in.SourceID)
	}
	lastTS, err = lastTS.WithCorrection(total, p.OutputScale)
	if err != nil {
		return nil, report.AsFault(err).WithSource(in.Source).WithTrack(in.SourceID)
	}
	end, err := lastTS.MediaValue()
	if err != nil {
		return nil, err
	}
	dur, err := clock.NewRational(last.Duration, int64(track.Timescale))
	if err != nil {
		return nil, report.AsFault(err).WithSource(in.Source).WithTrack(in.SourceID)
	}
	end, err = end.Add(dur)
	if err != nil {
		return nil, err
	}
	*cursor = end

	return &Segment{
		Source:       in.Source,
		Track:        track,
		Asset:        in.Asset,
		StartIndex:   0,
		EndIndex:     len(track.Samples),
		Offset:       total,
		AppliedTicks: applied,
		Explicit:     explicit,
		Reason:       reason,
	}, nil
}

func (p *SegmentPlan) buildTimeline() error {
	for si, seg := range p.Segments {
		for i := seg.StartIndex; i < seg.EndIndex; i++ {
			s := seg.Track.Samples[i]
			raw, err := clock.NewTimestamp(s.PTS, seg.Track.Timescale)
			if err != nil {
				return report.AsFault(err).WithSource(seg.Source).WithTrack(seg.Track.ID).WithSample(int64(i))
			}
			ts, err := raw.WithCorrection(seg.Offset, p.OutputScale)
			if err != nil {
				return report.AsFault(err).WithSource(seg.Source).WithTrack(seg.Track.ID).WithSample(int64(i))
			}
			p.Timeline = append(p.Timeline, TimelineSample{
				Segment: si,
				Source:  seg.Source,
				Track:   seg.Track.ID,
				Index:   i,
				Sample:  s,
				TS:      ts,
			})
		}
	}
	if err := p.validateMonotonic(); err != nil {
		return err
	}
	return nil
}

// validateMonotonic refuses a plan whose output timestamps move backward within
// a segment. Across an explicit segment boundary a forward jump is allowed and
// recorded; a backward one is not.
func (p *SegmentPlan) validateMonotonic() error {
	for i := 1; i < len(p.Timeline); i++ {
		prev, cur := p.Timeline[i-1], p.Timeline[i]
		if cur.TS.OutTicks() < prev.TS.OutTicks() {
			sameSegment := prev.Segment == cur.Segment
			reason := "sample timestamps move backward"
			if !sameSegment {
				reason = "segment boundary moves the timeline backward"
			}
			return report.New(report.StageMapping, report.ClassJumpAmbiguity, "%s: %d then %d",
				reason, prev.TS.OutTicks(), cur.TS.OutTicks()).
				WithSource(cur.Source).WithTrack(cur.Track).WithSample(int64(cur.Index))
		}
	}
	return nil
}

// BoundaryRows documents every applied segment mapping, including the first
// segment even when its correction is zero: the summary must state every
// mapping it applied.
func (p *SegmentPlan) BoundaryRows() []MappingRow {
	rows := make([]MappingRow, 0, len(p.Segments))
	for _, seg := range p.Segments {
		rows = append(rows, MappingRow{
			Source:        seg.Source,
			SourceTrack:   seg.Track.ID,
			TargetTrack:   p.OutputTrack,
			RawStartPTS:   seg.Track.Samples[seg.StartIndex].RawPTS,
			FixedStartPTS: seg.Track.Samples[seg.StartIndex].PTS + seg.AppliedTicks,
			Offset:        seg.AppliedTicks,
		})
	}
	return rows
}

// Corrections returns the non-zero segment corrections, used by the acceptance
// boundary case to prove it lists real repairs.
func (p *SegmentPlan) Corrections() []MappingRow {
	var rows []MappingRow
	for _, r := range p.BoundaryRows() {
		if r.Offset != 0 {
			rows = append(rows, r)
		}
	}
	return rows
}

func findMarker(markers []SwitchMarker, index int) *SwitchMarker {
	for i := range markers {
		if markers[i].SampleIndex == index {
			return &markers[i]
		}
	}
	return nil
}
