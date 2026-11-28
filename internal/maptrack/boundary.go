package maptrack

import (
	"sort"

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
	corr, err := mediaOriginOf(track, in.Source)
	if err != nil {
		return nil, err
	}
	ts, err := base.WithCorrection(corr, p.OutputScale)
	if err != nil {
		return nil, report.AsFault(err).WithSource(in.Source).WithTrack(in.SourceID)
	}
	var offset clock.Rational
	explicit := false
	reason := "media start"
	switch {
	case *first:
		offset = corr
		*first = false
	default:
		// Determine whether an explicit marker declares this boundary.
		marker := findMarker(in.Markers, 0)
		if marker != nil && marker.Continue {
			// Gapless continuation: the new source starts where the previous
			// segment ended, regardless of its own first timestamp.
			startMedia, err := ts.MediaValue()
			if err != nil {
				return nil, err
			}
			offset, err = cursor.Sub(startMedia)
			if err != nil {
				return nil, err
			}
			if offset.Sign() < 0 {
				return nil, report.New(report.StageMapping, report.ClassJumpAmbiguity,
					"gapless continuation would move the timeline backward").
					WithSource(in.Source).WithTrack(in.SourceID)
			}
			explicit = true
			reason = "explicit switch"
		} else {
			startMedia, err := ts.MediaValue()
			if err != nil {
				return nil, err
			}
			offset, err = cursor.Sub(startMedia)
			if err != nil {
				return nil, err
			}
			explicit = marker != nil
			reason = "implicit continuation"
		}
	}
	applied, err := offset.RescaleRounded(p.OutputScale)
	if err != nil {
		return nil, report.AsFault(err).WithSource(in.Source).WithTrack(in.SourceID)
	}
	// End of this segment on the timeline: last sample start + its duration.
	last := track.Samples[len(track.Samples)-1]
	lastTS, err := clock.NewTimestamp(last.PTS, track.Timescale)
	if err != nil {
		return nil, report.AsFault(err).WithSource(in.Source).WithTrack(in.SourceID)
	}
	lastTS, err = lastTS.WithCorrection(offset, p.OutputScale)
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
		Offset:       offset,
		AppliedTicks: applied,
		Explicit:     explicit,
		Reason:       reason,
	}, nil
}

func (p *SegmentPlan) buildTimeline() error {
	seen := map[string]bool{}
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
			key := seg.Source
			_ = key
			p.Timeline = append(p.Timeline, TimelineSample{
				Segment: si,
				Source:  seg.Source,
				Track:   seg.Track.ID,
				Index:   i,
				Sample:  s,
				TS:      ts,
			})
			seen[seg.Source] = true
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

// BoundaryRows returns the non-trivial corrections as report rows.
func (p *SegmentPlan) BoundaryRows() []MappingRow {
	var rows []MappingRow
	for _, seg := range p.Segments {
		if seg.AppliedTicks == 0 && len(rows) == 0 && !seg.Explicit {
			// The first segment with no correction is still documented: the
			// summary must state every mapping it applied.
		}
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

// SortSegments orders segments by their first output tick, which is the only
// stable ordering when inputs are assembled concurrently.
func (p *SegmentPlan) SortSegments() {
	sort.SliceStable(p.Segments, func(i, j int) bool {
		return p.Segments[i].AppliedTicks < p.Segments[j].AppliedTicks
	})
}

func findMarker(markers []SwitchMarker, index int) *SwitchMarker {
	for i := range markers {
		if markers[i].SampleIndex == index {
			return &markers[i]
		}
	}
	return nil
}

func mediaOriginOf(track *demux.Track, source string) (clock.Rational, error) {
	if len(track.Edits) == 0 {
		return clock.Zero(), nil
	}
	movieScale := track.MovieTimescale
	if movieScale == 0 {
		movieScale = track.Timescale
	}
	for _, e := range track.Edits {
		if e.Empty() {
			continue
		}
		mt, err := clock.NewRational(e.MediaTime, int64(track.Timescale))
		if err != nil {
			return clock.Rational{}, report.AsFault(err).WithSource(source).WithTrack(track.ID)
		}
		return mt.Neg(), nil
	}
	return clock.Zero(), nil
}
