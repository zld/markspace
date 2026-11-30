// Package bundle reconciles per-language delivery cues (subtitle, dialogue and
// sound-effect intervals) against video intervals on the shared integer
// timebase, and maps any drift back to the affected video byte ranges.
package bundle

import (
	"fmt"
	"sort"

	"medialint/internal/model"
)

// TrackKind is the kind of media a cue track carries.
type TrackKind string

const (
	TrackSubtitle TrackKind = "subtitle"
	TrackDialogue TrackKind = "dialogue"
	TrackSound    TrackKind = "sound"
)

// Valid reports whether the track kind is known.
func (k TrackKind) Valid() bool {
	switch k {
	case TrackSubtitle, TrackDialogue, TrackSound:
		return true
	}
	return false
}

// Track is one timed track belonging to a language pack.
type Track struct {
	Kind TrackKind
	// Cues are ordered half-open intervals on the bundle timebase.
	Cues []model.Interval
}

// Language is one localisation pack.
type Language struct {
	Tag    string
	Tracks []Track
}

// VideoSegment ties a video time interval to the byte range that renders it.
// A cue that drifts outside its expected video interval is mapped to the
// segments it touches, which is the interval a repair must rebuild.
type VideoSegment struct {
	Interval model.Interval
	Bytes    model.ByteRange
}

// CueExpectation says where a cue of one kind is expected to land in video.
type CueExpectation struct {
	Kind TrackKind
	// Video is the video interval the track is expected to cover.
	Video model.Interval
	// Tolerance is the maximum allowed tick distance outside Video before a
	// cue is treated as drifted.
	Tolerance model.Tick
}

// Config is a delivery bundle.
type Config struct {
	Timebase     model.Timebase
	Video        []VideoSegment
	Languages    []Language
	Expectations []CueExpectation
}

// Result is the delivery-check outcome.
type Result struct {
	Findings []*model.Error
	// Affected is the merged video byte ranges needing a rebuild.
	Affected []model.ByteRange
	// PerLanguage tallies counts by language tag and severity.
	PerLanguage map[string]map[model.Severity]int
}

// Validate checks every language pack against the configured expectations.
func Validate(cfg Config) (Result, error) {
	if cfg.Timebase.Timescale <= 0 {
		return Result{}, fmt.Errorf("bundle: timebase is unset")
	}
	res := Result{PerLanguage: map[string]map[model.Severity]int{}}
	add := func(e *model.Error) { res.Findings = append(res.Findings, e) }

	if len(cfg.Video) == 0 {
		return Result{}, fmt.Errorf("bundle: no video segments configured")
	}
	// Video segments must be ordered and non-overlapping.
	segs := make([]VideoSegment, len(cfg.Video))
	copy(segs, cfg.Video)
	sort.SliceStable(segs, func(i, j int) bool { return segs[i].Interval.Start < segs[j].Interval.Start })
	for i := 1; i < len(segs); i++ {
		if segs[i].Interval.Start < segs[i-1].Interval.End {
			return Result{}, fmt.Errorf("bundle: video segments overlap at tick %d", segs[i].Interval.Start)
		}
	}
	videoEnd := segs[len(segs)-1].Interval.End

	seenLang := map[string]bool{}
	for _, lang := range cfg.Languages {
		if seenLang[lang.Tag] {
			add(model.NewError(model.CodeCueDuplicate, "bundle", lang.Tag).
				WithDetail("language %q appears more than once", lang.Tag))
			continue
		}
		seenLang[lang.Tag] = true

		if res.PerLanguage[lang.Tag] == nil {
			res.PerLanguage[lang.Tag] = map[model.Severity]int{
				model.SeverityInfo: 0, model.SeverityWarning: 0, model.SeverityError: 0,
			}
		}
		before := len(res.Findings)

		seenTrack := map[TrackKind]bool{}
		for _, tr := range lang.Tracks {
			if !tr.Kind.Valid() {
				add(model.NewError(model.CodeCueMissing, "bundle", lang.Tag).
					WithDetail("unknown track kind %q", tr.Kind))
				continue
			}
			if seenTrack[tr.Kind] {
				add(model.NewError(model.CodeCueDuplicate, "bundle", lang.Tag).
					WithDetail("track %q appears more than once", tr.Kind))
				continue
			}
			seenTrack[tr.Kind] = true
			checkTrack(cfg, segs, lang.Tag, tr, videoEnd, add)
		}

		// Every expectation must be satisfied by a track of that kind.
		for _, exp := range cfg.Expectations {
			if !seenTrack[exp.Kind] {
				add(model.NewError(model.CodeCueMissing, "bundle", lang.Tag).
					WithTime(cfg.Timebase.Timescale, exp.Video).
					WithFailTick(int64(exp.Video.Start)).
					WithDetail("language has no %q track for expected interval %s", exp.Kind, exp.Video))
			}
		}

		for _, e := range res.Findings[before:] {
			res.PerLanguage[lang.Tag][e.Severity]++
		}
	}

	// Map every error-level finding onto the video byte ranges it touches.
	res.Affected = affectedBytes(segs, res.Findings)
	model.SortErrors(res.Findings)
	return res, nil
}

func checkTrack(cfg Config, segs []VideoSegment, tag string, tr Track, videoEnd model.Tick, add func(*model.Error)) {
	exp, hasExp := expectationFor(cfg.Expectations, tr.Kind)

	// Validate and order cues.
	cues := make([]model.Interval, 0, len(tr.Cues))
	for i, c := range tr.Cues {
		if !c.Valid() || c.Duration() == 0 {
			e := model.NewError(model.CodeCueInvalidInterval, "bundle", fmt.Sprintf("%s/%s[%d]", tag, tr.Kind, i)).
				WithTime(cfg.Timebase.Timescale, c).
				WithFailTick(int64(c.Start))
			e.Detail = fmt.Sprintf("cue %s is inverted or empty", c)
			add(e)
			continue
		}
		if c.Start < 0 || c.End > videoEnd {
			e := model.NewError(model.CodeCueInvalidInterval, "bundle", fmt.Sprintf("%s/%s[%d]", tag, tr.Kind, i)).
				WithTime(cfg.Timebase.Timescale, c).
				WithFailTick(int64(c.Start))
			dev := model.Tick(0)
			if c.End > videoEnd {
				dev = c.End - videoEnd
			}
			e.WithDeviations(int64(dev), 0)
			e.Detail = fmt.Sprintf("cue %s lies outside video timeline [0,%d)", c, videoEnd)
			add(e)
			continue
		}
		cues = append(cues, c)
	}
	sort.SliceStable(cues, func(i, j int) bool {
		if cues[i].Start != cues[j].Start {
			return cues[i].Start < cues[j].Start
		}
		return cues[i].End < cues[j].End
	})
	for i := 1; i < len(cues); i++ {
		if cues[i].Start < cues[i-1].End {
			add(model.NewError(model.CodeCueOverlap, "bundle", fmt.Sprintf("%s/%s", tag, tr.Kind)).
				WithTime(cfg.Timebase.Timescale, cues[i]).
				WithFailTick(int64(cues[i].Start)).
				WithDetail("cue %s overlaps previous cue ending at %d", cues[i], cues[i-1].End))
		}
	}

	if !hasExp {
		code, ok := driftCode(tr.Kind)
		if !ok {
			return
		}
		// Without an explicit expectation, require cues inside the video
		// timeline only; out-of-timeline is already reported above.
		_ = code
		return
	}

	tol := exp.Tolerance
	if tol < 0 {
		tol = 0
	}
	code, _ := driftCode(tr.Kind)
	for i, c := range cues {
		dev := exp.Video.Deviation(c)
		if dev <= tol {
			continue
		}
		label := fmt.Sprintf("%s/%s[%d]", tag, tr.Kind, i)
		e := model.NewError(code, "bundle", label).
			WithTime(cfg.Timebase.Timescale, c).
			WithFailTick(int64(c.Start)).
			WithDeviations(int64(dev), 0)
		e.Detail = fmt.Sprintf("cue %s drifts %d ticks outside expected %s (tolerance %d)",
			c, dev, exp.Video, tol)
		add(e)
	}
}

func driftCode(k TrackKind) (model.Code, bool) {
	switch k {
	case TrackSubtitle:
		return model.CodeCueSubtitleDrift, true
	case TrackDialogue:
		return model.CodeCueDialogueDrift, true
	case TrackSound:
		return model.CodeCueSoundDrift, true
	}
	return "", false
}

func expectationFor(exps []CueExpectation, k TrackKind) (CueExpectation, bool) {
	for _, e := range exps {
		if e.Kind == k {
			return e, true
		}
	}
	return CueExpectation{}, false
}

// affectedBytes maps findings to the video segments their intervals touch.
func affectedBytes(segs []VideoSegment, errs []*model.Error) []model.ByteRange {
	var out []model.ByteRange
	for _, e := range errs {
		if e.Severity < model.SeverityError {
			continue
		}
		if e.Time == nil {
			// A structural finding (missing/duplicate track) has no interval;
			// the whole configured track is affected.
			if e.Code == model.CodeCueMissing || e.Code == model.CodeCueDuplicate {
				out = append(out, allBytes(segs)...)
			}
			continue
		}
		out = append(out, touchBytes(segs, *e.Time)...)
	}
	return model.MergeByteRanges(out)
}

func touchBytes(segs []VideoSegment, iv model.Interval) []model.ByteRange {
	var out []model.ByteRange
	for _, s := range segs {
		if s.Interval.Overlaps(iv) {
			out = append(out, s.Bytes)
		}
	}
	return out
}

func allBytes(segs []VideoSegment) []model.ByteRange {
	out := make([]model.ByteRange, 0, len(segs))
	for _, s := range segs {
		out = append(out, s.Bytes)
	}
	return out
}

// SegmentFor maps a tick to the video segment that renders it, if any.
func SegmentFor(segs []VideoSegment, t model.Tick) (VideoSegment, bool) {
	for _, s := range segs {
		if s.Interval.Contains(t) {
			return s, true
		}
	}
	return VideoSegment{}, false
}
