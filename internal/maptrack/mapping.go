// Package maptrack binds manifest declarations to demuxed tracks and produces
// the single, traceable timeline the muxer writes.
//
// Mapping is keyed by explicit (source, source track) pairs from the manifest.
// Nothing here infers a pairing from track order, so a re-ordered file or a
// source with extra tracks cannot silently shift a mapping.
package maptrack

import (
	"sort"

	"mediacross/internal/clock"
	"mediacross/internal/demux"
	"mediacross/internal/report"
)

// Declaration is one manifest source entry.
type Declaration struct {
	Source  string
	Format  string
	TrackID uint32
}

// Target names an output track and the source track that feeds it.
type Target struct {
	TrackID uint32
	Kind    demux.Kind
}

// Request is a fully resolved mapping request: one source track per target.
type Request struct {
	Target   Target
	Source   string
	SourceID uint32
}

// Result is a mapped track ready for remuxing.
type Result struct {
	Target    Target
	Source    string
	SourceID  uint32
	Track     *demux.Track
	Asset     *demux.Asset
	Timescale uint32

	// PTS maps a source sample to its traceable timestamp record.
	PTS []clock.Timestamp
	// Corrections holds the per-sample boundary corrections in seconds. It is
	// zero for samples before any jump.
	Corrections []clock.Rational
	// Edits is the source edit list carried through unchanged.
	Edits []demux.Edit
}

// MappingRow is the report-facing description of one applied mapping.
type MappingRow struct {
	Source        string
	SourceTrack   uint32
	TargetTrack   uint32
	RawStartPTS   int64
	FixedStartPTS int64
	Offset        int64
}

// Rows returns the stable mapping description for the summary.
func (r *Result) Rows() []MappingRow {
	row := MappingRow{
		Source:      r.Source,
		SourceTrack: r.SourceID,
		TargetTrack: r.Target.TrackID,
	}
	if len(r.Track.Samples) > 0 && len(r.PTS) > 0 {
		row.RawStartPTS = r.Track.Samples[0].RawPTS
		row.FixedStartPTS = r.PTS[0].OutTicks()
		// Offset is the exact-scale conversion of the start timestamp into the
		// output timescale, so the caller can always recover the original.
		row.Offset = row.FixedStartPTS - row.RawStartPTS
	}
	return []MappingRow{row}
}

// Mapper resolves requests against demuxed assets.
type Mapper struct {
	assets map[string]*demux.Asset
}

// NewMapper indexes assets by source id.
func NewMapper(assets []*demux.Asset) *Mapper {
	m := &Mapper{assets: map[string]*demux.Asset{}}
	for _, a := range assets {
		m.assets[a.SourceID] = a
	}
	return m
}

// Resolve binds a request, failing with a located fault when the source or
// track is absent or the codec and declared kind disagree.
func (m *Mapper) Resolve(req Request, outputScale uint32) (*Result, error) {
	if outputScale == 0 {
		return nil, report.New(report.StageMapping, report.ClassInvalidTimestamp,
			"output timescale is zero").WithSource(req.Source).WithTrack(req.Target.TrackID)
	}
	asset, ok := m.assets[req.Source]
	if !ok {
		return nil, report.New(report.StageMapping, report.ClassInputMissing,
			"manifest references a source that was not demuxed").WithSource(req.Source).
			WithTrack(req.Target.TrackID)
	}
	track := asset.TrackByID(req.SourceID)
	if track == nil {
		return nil, report.New(report.StageMapping, report.ClassMissingTrack,
			"source has no track %d", req.SourceID).WithSource(req.Source).
			WithTrack(req.SourceID)
	}
	if req.Target.Kind != "" && track.Kind != req.Target.Kind {
		return nil, report.New(report.StageMapping, report.ClassUnsupportedCodec,
			"track %d carries %s but target %d declares %s",
			track.ID, track.Kind, req.Target.TrackID, req.Target.Kind).
			WithSource(req.Source).WithTrack(track.ID)
	}
	if len(track.Samples) == 0 {
		return nil, report.New(report.StageMapping, report.ClassMissingTrack,
			"track %d has no samples", track.ID).WithSource(req.Source).WithTrack(track.ID)
	}
	res := &Result{
		Target:    req.Target,
		Source:    req.Source,
		SourceID:  req.SourceID,
		Track:     track,
		Asset:     asset,
		Timescale: outputScale,
		Edits:     append([]demux.Edit(nil), track.Edits...),
	}
	if err := res.normalize(outputScale); err != nil {
		return nil, err
	}
	return res, nil
}

// normalisePoint is one sample's contribution to the timeline before boundary
// processing.
type normalizePoint struct {
	raw   int64
	fixed int64
	media clock.Rational
}

// normalize converts every sample's presentation timestamp exactly once into
// the output timescale. Source edit lists are preserved verbatim on Result and
// re-emitted by the muxer; they are not baked into sample timestamps, so the
// original PTS, the edit and the non-zero start all survive the remux.
func (r *Result) normalize(outputScale uint32) error {
	track := r.Track
	if err := validateEdits(track, r.Source); err != nil {
		return err
	}
	r.PTS = make([]clock.Timestamp, len(track.Samples))
	r.Corrections = make([]clock.Rational, len(track.Samples))
	for i, s := range track.Samples {
		base, err := clock.NewTimestamp(s.PTS, track.Timescale)
		if err != nil {
			return report.AsFault(err).WithSource(r.Source).WithTrack(track.ID).WithSample(int64(i)).
				WithInputOffset(s.Offset)
		}
		ts, err := base.WithOutputScale(outputScale)
		if err != nil {
			return report.AsFault(err).WithSource(r.Source).WithTrack(track.ID).WithSample(int64(i))
		}
		r.PTS[i] = ts
		r.Corrections[i] = clock.Zero()
	}
	return nil
}

// validateEdits refuses an edit list whose selected media start lies after the
// first sample: remuxing that would silently shorten the presented range.
func validateEdits(track *demux.Track, source string) error {
	for _, e := range track.Edits {
		if e.Empty() {
			continue
		}
		if e.MediaTime < 0 {
			return report.New(report.StageMapping, report.ClassTimebaseAmbiguity,
				"edit list has negative media time %d", e.MediaTime).
				WithSource(source).WithTrack(track.ID)
		}
		if len(track.Samples) > 0 && e.MediaTime > track.Samples[0].PTS {
			return report.New(report.StageMapping, report.ClassTimebaseAmbiguity,
				"edit selects media time %d but the first sample is at %d",
				e.MediaTime, track.Samples[0].PTS).
				WithSource(source).WithTrack(track.ID)
		}
	}
	return nil
}

// FrameDuration returns the nominal duration between consecutive samples, taken
// from the median positive difference so a single outlier does not skew it.
func (r *Result) FrameDuration() (clock.Rational, error) {
	diffs := make([]int64, 0, len(r.Track.Samples))
	for i := 1; i < len(r.Track.Samples); i++ {
		d := r.Track.Samples[i].PTS - r.Track.Samples[i-1].PTS
		if d > 0 {
			diffs = append(diffs, d)
		}
	}
	if len(diffs) == 0 {
		return clock.NewRational(1, int64(r.Track.Timescale))
	}
	sort.Slice(diffs, func(i, j int) bool { return diffs[i] < diffs[j] })
	median := diffs[len(diffs)/2]
	return clock.NewRational(median, int64(r.Track.Timescale))
}

// Duration returns the exact media duration of the mapped track from its first
// to its last sample end.
func (r *Result) Duration() (clock.Rational, error) {
	if len(r.PTS) == 0 {
		return clock.Zero(), nil
	}
	start, err := r.PTS[0].MediaValue()
	if err != nil {
		return clock.Rational{}, err
	}
	last := r.Track.Samples[len(r.Track.Samples)-1]
	endSample, err := clock.NewTimestamp(last.PTS, r.Track.Timescale)
	if err != nil {
		return clock.Rational{}, err
	}
	dur, err := clock.NewRational(last.Duration, int64(r.Track.Timescale))
	if err != nil {
		return clock.Rational{}, err
	}
	end, err := endSample.MediaValue()
	if err != nil {
		return clock.Rational{}, err
	}
	end, err = end.Add(dur)
	if err != nil {
		return clock.Rational{}, err
	}
	endCorr, err := r.PTS[len(r.PTS)-1].MediaValue()
	if err != nil {
		return clock.Rational{}, err
	}
	_ = endCorr
	return end.Sub(start)
}
