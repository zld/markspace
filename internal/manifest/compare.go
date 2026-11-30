package manifest

import (
	"sort"

	"regress/internal"
	fmp4 "regress/internal/mp4"
)

// Tolerance is the boundary comparison tolerance: manifest boundaries are
// declared in whole ticks, while fragment times are derived from tfdt and
// sample durations. A single tick admits rounding without hiding real drift.
type Tolerance struct {
	Ticks int64
	Nanos int64
}

// DefaultTolerance admits one media tick or one millisecond, whichever is
// larger, so 90 kHz and 48 kHz tracks behave alike.
func DefaultTolerance() Tolerance { return Tolerance{Ticks: 1, Nanos: 1_000_000} }

// BoundaryCheck is the result of comparing one declared segment against the
// fragment it references.
type BoundaryCheck struct {
	Representation string
	Track          string
	Segment        int
	Fragment       int
	DeclaredNs     int64
	ActualNs       int64
	DeltaNs        int64
	DeltaTicks     int64
	WithinTol      bool
	EndDeclaredNs  int64
	EndActualNs    int64
	EndDeltaNs     int64
	EndWithinTol   bool
	KeyframeHit    bool
}

// Report is the aggregate comparison result.
type Report struct {
	Checks          []BoundaryCheck
	Findings        []core.Finding
	Segments        int
	BoundaryMatches int
	EndMismatches   int
	KeyframeMatches int
	KeyframeTotal   int
}

// BoundaryMatchRate is the fraction of declared segments whose boundaries
// match the media within tolerance.
func (r Report) BoundaryMatchRate() float64 {
	if r.Segments == 0 {
		return 1
	}
	return float64(r.BoundaryMatches) / float64(r.Segments)
}

// KeyframeHitRate is the fraction of declared segments whose keyframe is
// present in the fragment index.
func (r Report) KeyframeHitRate() float64 {
	if r.KeyframeTotal == 0 {
		return 1
	}
	return float64(r.KeyframeMatches) / float64(r.KeyframeTotal)
}

// Compare checks every representation's declared segments against the parsed
// segment media. Each representation's track must exist in the media, and
// every declared boundary must match the referenced fragment's start time and
// land on a real keyframe.
func Compare(m *Manifest, media *fmp4.Segment, tol Tolerance) (Report, error) {
	rep := Report{}
	if media == nil {
		return rep, core.NewError(core.CodeFragmentInvalid, core.PhaseFragment, "no media segment parsed")
	}
	byID := make(map[uint32]fmp4.TrackInfo)
	for _, t := range media.Tracks {
		byID[t.ID] = t
	}
	for _, r := range m.SortedRepresentations() {
		decl, ok := m.TrackID(r.Track)
		if !ok {
			return rep, core.NewError(core.CodeManifestInvalid, core.PhaseManifest,
				"representation %q references unknown track %q", r.ID, r.Track)
		}
		mt, ok := byID[decl.MediaTrackID]
		if !ok {
			rep.Findings = append(rep.Findings, core.NewFinding(
				core.CodeManifestInvalid, core.PhaseManifest, core.SeverityError,
				"representation %q has no media track %q", r.ID, r.Track).WithTrack(r.Track))
			continue
		}
		if mt.Timescale != uint32(decl.Timescale) {
			rep.Findings = append(rep.Findings, core.NewFinding(
				core.CodeTimebaseInvalid, core.PhaseManifest, core.SeverityError,
				"representation %q manifest timescale %d, media timescale %d",
				r.ID, decl.Timescale, mt.Timescale).WithTrack(r.Track))
		}
		clock, err := decl.Clock()
		if err != nil {
			return rep, err
		}
		var fr *fmp4.Fragment
		frags := media.Fragments
		for i := range r.Segments {
			segDecl := r.Segments[i]
			rep.Segments++
			if segDecl.Fragment >= len(frags) {
				rep.Findings = append(rep.Findings, core.NewFinding(
					core.CodeSampleOutOfRange, core.PhaseFragment, core.SeverityError,
					"representation %q segment %d references fragment %d of %d",
					r.ID, i, segDecl.Fragment, len(frags)).WithTrack(r.Track))
				continue
			}
			fr = &frags[segDecl.Fragment]
			declaredNs, err := clock.ToNanos(segDecl.StartTicks)
			if err != nil {
				return rep, err
			}
			base := fr.BaseTimes[mt.ID]
			actualNs, err := clock.ToNanosUnsigned(base)
			if err != nil {
				return rep, err
			}
			delta := declaredNs - actualNs
			within := absTicks(delta, clock) <= tol.Ticks
			if tol.Nanos > 0 && abs64(delta) <= tol.Nanos {
				within = true
			}
			check := BoundaryCheck{
				Representation: r.ID,
				Track:          r.Track,
				Segment:        i,
				Fragment:       segDecl.Fragment,
				DeclaredNs:     declaredNs,
				ActualNs:       actualNs,
				DeltaNs:        delta,
				DeltaTicks:     toTicks(delta, clock),
				WithinTol:      within,
			}
			if within {
				rep.BoundaryMatches++
			} else {
				rep.Findings = append(rep.Findings, core.NewFinding(
					core.CodeBoundaryDeviation, core.PhaseManifest, core.SeverityError,
					"representation %q segment %d declared %d ns, fragment base %d ns, delta %d ns",
					r.ID, i, declaredNs, actualNs, delta).WithTrack(r.Track))
			}
			// End boundary: the declared segment end must match the media
			// time the fragment's samples actually cover.
			declaredEndNs, err := clock.ToNanos(segDecl.EndTicks())
			if err != nil {
				return rep, err
			}
			actualDur := fr.TrackDuration[mt.ID]
			actualEndNs, err := clock.ToNanosUnsigned(base + actualDur)
			if err != nil {
				return rep, err
			}
			endDelta := declaredEndNs - actualEndNs
			endWithin := absTicks(endDelta, clock) <= tol.Ticks
			if tol.Nanos > 0 && abs64(endDelta) <= tol.Nanos {
				endWithin = true
			}
			check.EndDeclaredNs = declaredEndNs
			check.EndActualNs = actualEndNs
			check.EndDeltaNs = endDelta
			check.EndWithinTol = endWithin
			if !endWithin {
				rep.EndMismatches++
				rep.BoundaryMatches--
				rep.Findings = append(rep.Findings, core.NewFinding(
					core.CodeBoundaryDeviation, core.PhaseManifest, core.SeverityError,
					"representation %q segment %d declared end %d ns, fragment media end %d ns, delta %d ns",
					r.ID, i, declaredEndNs, actualEndNs, endDelta).WithTrack(r.Track))
			}
			if segDecl.Keyframe {
				rep.KeyframeTotal++
				hit := keyframeAt(media, mt.ID, clock, segDecl.StartTicks, tol)
				check.KeyframeHit = hit
				if hit {
					rep.KeyframeMatches++
				} else {
					rep.Findings = append(rep.Findings, core.NewFinding(
						core.CodeKeyframeMissing, core.PhaseFragment, core.SeverityError,
						"representation %q segment %d declares a keyframe at %d ticks that the fragment index does not hit",
						r.ID, i, segDecl.StartTicks).WithTrack(r.Track))
				}
			}
			rep.Checks = append(rep.Checks, check)
		}
	}
	rep.Findings = append(rep.Findings, checkTrackFormat(m, byID)...)
	sortChecks(rep.Checks)
	core.SortFindings(rep.Findings)
	return rep, nil
}

// checkTrackFormat compares each declared track's audio channel layout and
// sample rate, and its video color metadata, against the media. A mismatch is
// a stable-format finding so inconsistent or conflicting tracks are reported
// even when their boundaries match.
func checkTrackFormat(m *Manifest, media map[uint32]fmp4.TrackInfo) []core.Finding {
	var out []core.Finding
	for _, t := range m.Tracks {
		mt, ok := media[t.MediaTrackID]
		if !ok {
			continue
		}
		switch t.Kind {
		case KindAudio:
			if int64(mt.SampleRate) != t.SampleRate {
				out = append(out, core.NewFinding(
					core.CodeManifestInvalid, core.PhaseManifest, core.SeverityError,
					"audio track %q manifest sample rate %d, media %d", t.ID, t.SampleRate, mt.SampleRate).
					WithTrack(t.ID))
			}
			if t.Channels > 0 && int(mt.ChannelCount) != t.Channels {
				out = append(out, core.NewFinding(
					core.CodeManifestInvalid, core.PhaseManifest, core.SeverityError,
					"audio track %q manifest channels %d, media %d", t.ID, t.Channels, mt.ChannelCount).
					WithTrack(t.ID))
			}
			if want := layoutChannels(t.Layout); want != 0 && int(mt.ChannelCount) != want {
				out = append(out, core.NewFinding(
					core.CodeManifestInvalid, core.PhaseManifest, core.SeverityError,
					"audio track %q layout %q implies %d channels, media has %d",
					t.ID, t.Layout, want, mt.ChannelCount).WithTrack(t.ID))
			}
		case KindVideo:
			if t.Color == nil {
				continue
			}
			if mt.Color == nil {
				out = append(out, core.NewFinding(
					core.CodeManifestInvalid, core.PhaseManifest, core.SeverityError,
					"video track %q declares color %q but the media carries none", t.ID, t.Color.Scheme).
					WithTrack(t.ID))
				continue
			}
			if t.Color.Scheme != mt.Color.Type ||
				t.Color.Primaries != mt.Color.Primaries ||
				t.Color.Transfer != mt.Color.Transfer ||
				t.Color.Matrix != mt.Color.Matrix {
				out = append(out, core.NewFinding(
					core.CodeManifestInvalid, core.PhaseManifest, core.SeverityError,
					"video track %q color %s/%d/%d/%d conflicts with media %s/%d/%d/%d",
					t.ID, t.Color.Scheme, t.Color.Primaries, t.Color.Transfer, t.Color.Matrix,
					mt.Color.Type, mt.Color.Primaries, mt.Color.Transfer, mt.Color.Matrix).
					WithTrack(t.ID))
			}
		}
	}
	return out
}

// layoutChannels maps a layout name to its channel count, or 0 if unknown.
func layoutChannels(layout string) int {
	switch layout {
	case "mono":
		return 1
	case "stereo":
		return 2
	case "5.1":
		return 6
	case "7.1":
		return 8
	default:
		return 0
	}
}

// keyframeAt reports whether a decoded keyframe in the fragment index lands on
// the declared segment start, within tolerance.
func keyframeAt(media *fmp4.Segment, trackID uint32, clock core.Rational, ticks int64, tol Tolerance) bool {
	want, err := clock.ToNanos(ticks)
	if err != nil {
		return false
	}
	// Binary search the cues for this track by media tick.
	cues := make([]fmp4.Cue, 0, len(media.Cues))
	for _, c := range media.Cues {
		if c.TrackID == trackID {
			cues = append(cues, c)
		}
	}
	lo := sort.Search(len(cues), func(i int) bool {
		ns, err := clock.ToNanosUnsigned(cues[i].Time)
		return err == nil && ns >= want
	})
	for _, i := range []int{lo - 1, lo} {
		if i < 0 || i >= len(cues) {
			continue
		}
		ns, err := clock.ToNanosUnsigned(cues[i].Time)
		if err != nil {
			continue
		}
		if abs64(ns-want) <= tol.Nanos || absTicks(ns-want, clock) <= tol.Ticks {
			return true
		}
	}
	return false
}

// KeyframeIndexHitRate returns the fraction of media keyframes that are found
// by time lookup for every declared keyframe segment, used by the demo to
// report index completeness.
func (r Report) KeyframeIndexHitRate() float64 { return r.KeyframeHitRate() }

func toTicks(deltaNs int64, clock core.Rational) int64 {
	t, err := clock.FromNanos(deltaNs)
	if err != nil {
		return 0
	}
	return t
}

func absTicks(deltaNs int64, clock core.Rational) int64 {
	t := toTicks(deltaNs, clock)
	if t < 0 {
		return -t
	}
	return t
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func sortChecks(c []BoundaryCheck) {
	sort.SliceStable(c, func(i, j int) bool {
		if c[i].Track != c[j].Track {
			return c[i].Track < c[j].Track
		}
		if c[i].Representation != c[j].Representation {
			return c[i].Representation < c[j].Representation
		}
		return c[i].Segment < c[j].Segment
	})
}
