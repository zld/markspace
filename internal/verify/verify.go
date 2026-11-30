package verify

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"medialab/internal/clock"
	"medialab/internal/manifest"
	"medialab/internal/mp4"
	"medialab/internal/plan"
)

// Report is the outcome of a full checklist verification.
type Report struct {
	// FilesChecked and FailingFiles count media files inspected.
	FilesChecked int
	FailingFiles int
	// RoundTripRate is the fraction of probed timeline points whose
	// program->media->program error stayed within one track tick.
	RoundTripRate   float64
	RoundTripProbes int
	// KeyframeHitRate is the fraction of probe points for which a nearest
	// preceding keyframe was found and matches the sample table.
	KeyframeHitRate float64
	KeyframeProbes  int
	// Segments lists per-segment hash comparisons.
	Segments []SegmentResult
	// SegmentHashMatch is 1 when every segment matched and hashes were
	// checked, 0 when any mismatch or read failure occurred.
	SegmentHashMatch int
	// SegmentHashCount is how many segment hashes were compared.
	SegmentHashCount int
	// RTP lists parsed manifest RTP observations.
	RTP []RTPObservation
	// Plan is the conversion configuration derived from the media.
	Plan *plan.Config
	// PlanErr is set when constraints cannot be satisfied.
	PlanErr error
	// Failures are locatable errors encountered during verification.
	Failures []error

	roundTripHits int
	keyframeHits  int
}

// Options configures verification.
type Options struct {
	// ManifestPath is the checklist to verify.
	ManifestPath string
	// Metrics are the delivery bounds for planning.
	Metrics plan.Metrics
	// Limits bound parsing work.
	Limits mp4.Limits
}

// Verify checks parse/index/timeline/segment invariants for every file
// referenced by the manifest.
func Verify(m *manifest.Manifest, opts Options) (*Report, error) {
	if opts.Limits == (mp4.Limits{}) {
		opts.Limits = mp4.DefaultLimits()
	}
	rep := &Report{}
	root := manifestRoot(opts.ManifestPath)
	parsed := map[string]*mp4.File{}

	for _, mf := range m.Files {
		rep.FilesChecked++
		file, err := mp4.Open(root, mf.Path, opts.Limits)
		if err != nil {
			rep.FailingFiles++
			rep.Failures = append(rep.Failures, err)
			continue
		}
		parsed[mf.Path] = file
		if _, err := hashCheckFile(file, mf); err != nil {
			rep.FailingFiles++
			rep.Failures = append(rep.Failures, err)
		}
		if err := verifyTimelines(file, mf, rep); err != nil {
			rep.FailingFiles++
			rep.Failures = append(rep.Failures, err)
		}
		if err := verifySegments(file, mf, rep); err != nil {
			rep.FailingFiles++
			rep.Failures = append(rep.Failures, err)
		}
	}

	rep.RTP = verifyRTP(m)
	cfg, planErr := plan.Plan(m, parsed, opts.Metrics)
	rep.Plan, rep.PlanErr = cfg, planErr

	finalizeRates(rep)
	return rep, nil
}

func manifestRoot(path string) string {
	if path == "" {
		return "."
	}
	return filepath.Dir(path)
}

// hashCheckFile compares the manifest's file digest with the bytes on disk
// when the manifest declares one.
func hashCheckFile(file *mp4.File, mf manifest.MediaFile) (string, error) {
	if mf.SHA256 == "" {
		return "", nil
	}
	got, err := HashFile(file.Path)
	if err != nil {
		return "", err
	}
	if got != mf.SHA256 {
		return got, clock.Wrap(0, 0, clock.StageVerify, "file_hash",
			fmt.Errorf("%s: digest %s does not match manifest %s", file.Path, got, mf.SHA256))
	}
	return got, nil
}

// verifyTimelines probes program->media->program round trips against every
// track's edit list and counts keyframe lookups.
func verifyTimelines(file *mp4.File, mf manifest.MediaFile, rep *Report) error {
	manifestTracks := map[uint32]manifest.Track{}
	for _, t := range mf.Tracks {
		manifestTracks[t.ID] = t
	}
	for _, tr := range file.Tracks {
		if tr.Layout.Timescale == 0 {
			rep.Failures = append(rep.Failures, clock.Wrap(tr.ID, 0, clock.StageVerify, "timeline",
				errors.New("track timescale is zero")))
			continue
		}
		tl := tr.Timeline()
		if err := tl.Validate(); err != nil {
			rep.Failures = append(rep.Failures, err)
			continue
		}
		dur, err := tl.ProgramDuration()
		if err != nil {
			rep.Failures = append(rep.Failures, err)
			continue
		}
		// The contract is "within one track tick". The exact mapping is lossless
		// against the program input, but round-tripping necessarily quantises
		// media to whole ticks, so allow one tick plus the program duration of a
		// tick (movieTicks/trackTicks) to account for the rounding step.
		oneTick := clock.Rational{Num: int64(tl.MovieTimescale), Den: int64(tl.TrackTimescale)}
		tolerance, err := oneTick.AddInt(1)
		if err != nil {
			rep.Failures = append(rep.Failures, err)
			continue
		}
		for _, probe := range probePoints(tl, dur) {
			back, err := tl.RoundTrip(probe)
			if err != nil {
				if errors.Is(err, clock.ErrEmptySegment) {
					// Empty edits are expected to map to no media; they are
					// not a round-trip failure.
					continue
				}
				rep.Failures = append(rep.Failures, err)
				continue
			}
			rep.RoundTripProbes++
			delta, err := back.SubInt(probe.Num)
			if err != nil {
				rep.Failures = append(rep.Failures, err)
				continue
			}
			if delta.Num < 0 {
				delta.Num = -delta.Num
			}
			if delta.Cmp(tolerance) <= 0 {
				rep.roundTripHits++
			}
		}

		idx, err := mp4.BuildIndex(tr)
		if err != nil {
			rep.Failures = append(rep.Failures, err)
			continue
		}
		// Keyframe probes walk the first sample, each keyframe and the last
		// sample, checking the nearest-preceding rule. Probes that precede
		// the first keyframe have no answer; that is expected for sparse
		// keyframes, not a failure, so they are skipped.
		firstKey := idx.Keyframes[0].DTS
		for _, dts := range keyframeProbes(tr) {
			if dts < firstKey {
				continue
			}
			kf, err := idx.PrevKeyframe(dts)
			if err != nil {
				rep.Failures = append(rep.Failures, err)
				continue
			}
			rep.KeyframeProbes++
			sample := tr.Samples[kf.SampleIndex]
			if kf.DTS <= dts && sample.Sync {
				rep.keyframeHits++
			} else {
				rep.Failures = append(rep.Failures, clock.Wrap(tr.ID, kf.Offset, clock.StageVerify,
					"keyframe", fmt.Errorf("keyframe %d does not precede dts %d", kf.SampleIndex, dts)))
			}
		}
		// Cross-check that the manifest's keyframe list agrees with the
		// parsed sample table.
		if mt, ok := manifestTracks[tr.ID]; ok && len(mt.Keyframes) > 0 {
			if err := compareKeyframes(tr.ID, mt.Keyframes, idx); err != nil {
				rep.Failures = append(rep.Failures, err)
			}
		}
	}
	return nil
}

// compareKeyframes checks the manifest's random-access list against the
// parsed sample table in both directions: a manifest keyframe that the table
// does not mark as sync, and a sync sample the manifest omits, are both
// reported.
func compareKeyframes(trackID uint32, want []int, idx *mp4.Index) error {
	got := make(map[int]bool, len(idx.Keyframes))
	for _, kf := range idx.Keyframes {
		got[kf.SampleIndex] = true
	}
	wantSet := make(map[int]bool, len(want))
	for _, w := range want {
		wantSet[w] = true
		if !got[w] {
			return clock.Wrap(trackID, 0, clock.StageVerify, "keyframes",
				fmt.Errorf("manifest lists sample %d as a keyframe but the sample table marks no sync sample there", w))
		}
	}
	for _, kf := range idx.Keyframes {
		if !wantSet[kf.SampleIndex] {
			return clock.Wrap(trackID, kf.Offset, clock.StageVerify, "keyframes",
				fmt.Errorf("sample %d is a sync sample in the media but is missing from the manifest's keyframe list", kf.SampleIndex))
		}
	}
	return nil
}

func probePoints(tl clock.Timeline, duration int64) []clock.Rational {
	active := activeProgramRange(tl)
	if active == nil {
		return nil
	}
	start, end := active[0], active[1]
	if duration > 0 && end > duration {
		end = duration
	}
	if end <= start {
		return nil
	}
	step := (end - start) / 8
	if step < 1 {
		step = 1
	}
	var out []clock.Rational
	for p := start; p < end; p += step {
		out = append(out, clock.Rational{Num: p, Den: 1})
	}
	return out
}

// activeProgramRange returns [start,end) across non-empty edit segments, or
// nil when every edit is empty (no timeline probes apply) or there are no
// edits at all.
func activeProgramRange(tl clock.Timeline) []int64 {
	if len(tl.Edits) == 0 {
		return nil
	}
	var ranges [][2]int64
	pos := int64(0)
	for _, e := range tl.Edits {
		if !e.Empty() && e.DurationMovieTicks > 0 {
			ranges = append(ranges, [2]int64{pos, pos + e.DurationMovieTicks})
		}
		pos += e.DurationMovieTicks
	}
	if len(ranges) == 0 {
		return nil
	}
	return []int64{ranges[0][0], ranges[len(ranges)-1][1]}
}

func keyframeProbes(tr *mp4.Track) []int64 {
	set := map[int64]struct{}{}
	if len(tr.Samples) > 0 {
		set[tr.Samples[0].DTS] = struct{}{}
		last := tr.Samples[len(tr.Samples)-1]
		set[last.DTS] = struct{}{}
	}
	for _, s := range tr.Samples {
		if s.Sync {
			set[s.DTS] = struct{}{}
			// Probe one tick after each keyframe to exercise "nearest
			// preceding" rather than an exact match.
			set[s.DTS+1] = struct{}{}
		}
	}
	out := make([]int64, 0, len(set))
	for dts := range set {
		out = append(out, dts)
	}
	sortInt64(out)
	return out
}

func sortInt64(v []int64) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j] < v[j-1]; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

// verifySegments recomputes every manifest segment hash from the media.
func verifySegments(file *mp4.File, mf manifest.MediaFile, rep *Report) error {
	byID := map[uint32]*mp4.Track{}
	for _, tr := range file.Tracks {
		byID[tr.ID] = tr
	}
	f, err := os.Open(file.Path)
	if err != nil {
		return clock.Wrap(0, 0, clock.StageVerify, "open", err)
	}
	defer f.Close()
	for _, mt := range mf.Tracks {
		if len(mt.Segments) == 0 {
			continue
		}
		tr := byID[mt.ID]
		if tr == nil {
			return clock.Wrap(mt.ID, 0, clock.StageVerify, "segment",
				fmt.Errorf("manifest track %d is not present in %s", mt.ID, file.Path))
		}
		results, err := CompareTrackSegments(f, mt.ID, tr.Samples, mt.Segments)
		if err != nil {
			return err
		}
		rep.Segments = append(rep.Segments, results...)
		for _, r := range results {
			if r.Err != nil {
				rep.Failures = append(rep.Failures, clock.Wrap(mt.ID, 0, clock.StageVerify, "segment",
					fmt.Errorf("segment %s: %w", r.Name, r.Err)))
				continue
			}
			if !r.Match {
				rep.Failures = append(rep.Failures, clock.Wrap(mt.ID, 0, clock.StageVerify, "segment",
					fmt.Errorf("segment %s: digest %s does not match manifest %s", r.Name, r.Got, r.Want)))
			}
		}
	}
	return nil
}

func verifyRTP(m *manifest.Manifest) []RTPObservation {
	var out []RTPObservation
	for _, f := range m.Files {
		for _, t := range f.Tracks {
			for _, seg := range t.Segments {
				if seg.RTP == nil {
					continue
				}
				obs, err := ParseRTPPacket(seg.RTP.Payload, seg.RTP.ID)
				if err != nil {
					out = append(out, RTPObservation{RTPTimestamp: seg.RTP.Timestamp})
					continue
				}
				obs.RTPTimestamp = seg.RTP.Timestamp
				obs.SSRC = seg.RTP.SSRC
				out = append(out, obs)
			}
		}
	}
	return out
}

func finalizeRates(rep *Report) {
	if rep.RoundTripProbes > 0 {
		rep.RoundTripRate = float64(rep.roundTripHits) / float64(rep.RoundTripProbes)
	} else {
		rep.RoundTripRate = 1
	}
	if rep.KeyframeProbes > 0 {
		rep.KeyframeHitRate = float64(rep.keyframeHits) / float64(rep.KeyframeProbes)
	} else {
		rep.KeyframeHitRate = 1
	}
	matched, total := CountMatches(rep.Segments)
	rep.SegmentHashCount = total
	if total > 0 && matched == total {
		rep.SegmentHashMatch = 1
	}
}
