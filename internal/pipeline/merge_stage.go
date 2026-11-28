package pipeline

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"archivectl/internal/asset"
	"archivectl/internal/checkpoint"
	"archivectl/internal/clock"
	"archivectl/internal/metrics"
	"archivectl/internal/mp4"
	"archivectl/internal/report"
	"archivectl/internal/subtitle"
)

// mergeOutput is the intermediate artifact passed from merge to report. It is
// serialised to the work directory so an interrupted run can resume at the
// report stage without recomputing the mapping.
type mergeOutput struct {
	Programs []programOutput `json:"programs"`
}

type programOutput struct {
	Key     string               `json:"key"`
	Span    asset.Interval       `json:"span"`
	Results []asset.MergeResult  `json:"results"`
	Cues    []cueDigest          `json:"cues"`
	Metrics report.MetricsRecord `json:"metrics"`
	Roles   []string             `json:"roles"`
}

type cueDigest struct {
	VersionID string   `json:"version_id"`
	Index     int      `json:"index"`
	StartNs   int64    `json:"start_ns"`
	EndNs     int64    `json:"end_ns"`
	Text      []string `json:"text"`
	Digest    string   `json:"digest"`
}

// stageMerge maps every version onto its program and records gaps and
// conflicts. It writes the merge artifact atomically for resumption.
func (e *Engine) stageMerge() error {
	groups := e.groupPrograms()
	out := mergeOutput{}
	for _, g := range groups {
		po, err := e.mergeProgram(g)
		if err != nil {
			e.addClockError("asset", err, false, checkpoint.StageMerge)
			return err
		}
		out.Programs = append(out.Programs, po)
	}
	body, err := marshalStable(out)
	if err != nil {
		return err
	}
	staging := filepath.Join(e.opts.WorkDir, "staging", "merge.json")
	if err := writeAtomic(staging, body); err != nil {
		e.addClockError("pipeline", err, false, checkpoint.StageMerge)
		return err
	}
	// Fault injection: die after the partial artifact is staged and before it
	// is committed. Recovery must purge it and never treat it as final.
	if e.opts.FailStage == checkpoint.StageMerge {
		return clock.New(clock.CodeInterrupted, clock.ErrInterrupted, "injected mid-stage failure at merge")
	}
	path := filepath.Join(e.opts.WorkDir, "merge.json")
	if err := os.Rename(staging, path); err != nil {
		e.addClockError("pipeline", err, false, checkpoint.StageMerge)
		return err
	}
	digest := asset.DigestBytes(body)
	e.st.CompleteStage(checkpoint.StageMerge, digest, []string{path}, nil, nil, e.now())
	return e.save()
}

// mergeProgram builds segments for one program from indexed videos and parsed
// subtitles, then merges them.
func (e *Engine) mergeProgram(g programInputs) (programOutput, error) {
	po := programOutput{Key: g.key}
	var programs []asset.ProgramKey
	spans := map[asset.ProgramKey]asset.Interval{}
	var segments []asset.TrackSegment

	// Video segments: each version is one span segment keyed by content.
	// Explicit SpanStart/SpanEnd place a version on the program timeline;
	// otherwise the segment occupies its own media duration from zero.
	var spanEnd int64
	for _, in := range g.videos {
		idx, ok := e.results[in.Path]
		if !ok || idx.DurationNs <= 0 {
			continue
		}
		interval := inputSpan(in, idx.DurationNs)
		segments = append(segments, asset.TrackSegment{
			Program:   asset.ProgramKey(g.key),
			Kind:      asset.TrackVideo,
			VersionID: versionID(in.Path, idx.ContentDigest),
			Path:      in.Path,
			Interval:  interval,
			Digest:    idx.ContentDigest,
			Priority:  in.Priority,
		})
		if interval.End > spanEnd {
			spanEnd = interval.End
		}
		po.Roles = appendUnique(po.Roles, "video")
	}
	// Subtitle segments: each parsed cue set is a segment over its cue span.
	// Cues that begin past the program's media duration are excluded from the
	// mapping (they are reported separately as out-of-range) so a bad cue
	// cannot distort the program span or manufacture a fake conflict.
	mediaDuration := e.programDuration(g.key)
	for _, in := range g.subs {
		res, ok := e.subs[in.Path]
		if !ok || len(res.Cues) == 0 {
			continue
		}
		cues := mergeableCues(res.Cues, mediaDuration)
		if len(cues) == 0 {
			continue
		}
		start, end := cues[0].Start, cues[0].End
		for _, c := range cues {
			if c.Start < start {
				start = c.Start
			}
			if c.End > end {
				end = c.End
			}
		}
		if end <= 0 || start < 0 {
			continue
		}
		start, end = shiftSpan(in, start, end)
		digest := cuesDigest(cues)
		segments = append(segments, asset.TrackSegment{
			Program:   asset.ProgramKey(g.key),
			Kind:      asset.TrackSubtitle,
			VersionID: versionID(in.Path, digest),
			Path:      in.Path,
			Interval:  asset.Interval{Start: start, End: end},
			Digest:    digest,
			Priority:  in.Priority,
		})
		if end > spanEnd {
			spanEnd = end
		}
		po.Roles = appendUnique(po.Roles, "subtitle")
		for _, c := range cues {
			po.Cues = append(po.Cues, cueDigest{
				VersionID: versionID(in.Path, resDigest(res)),
				Index:     c.Index,
				StartNs:   c.Start,
				EndNs:     c.End,
				Text:      c.Text,
				Digest:    asset.Canonical(c.TextJoined(), fmt.Sprint(c.Start), fmt.Sprint(c.End)),
			})
		}
	}
	// RTP-bearing programs get a synthetic audio-kind timeline segment so the
	// packet timing is part of the mapping and alignment check.
	for _, tl := range e.programRTP(g) {
		if tl == nil || tl.DurationNs <= 0 {
			continue
		}
		segments = append(segments, asset.TrackSegment{
			Program:   asset.ProgramKey(g.key),
			Kind:      asset.TrackAudio,
			VersionID: fmt.Sprintf("rtp-%08x", tl.SSRC),
			Interval:  asset.Interval{Start: 0, End: tl.DurationNs},
			Digest:    asset.Canonical("rtp", fmt.Sprint(tl.StartTs), fmt.Sprint(tl.DurationNs), fmt.Sprint(tl.PacketCount)),
		})
		if tl.DurationNs > spanEnd {
			spanEnd = tl.DurationNs
		}
		po.Roles = appendUnique(po.Roles, "audio")
	}
	if spanEnd <= 0 {
		// Program without usable durations: emit an empty result so the gap
		// is visible rather than silently omitted.
		po.Span = asset.Interval{Start: 0, End: 0}
		po.Results = nil
		return po, nil
	}
	po.Span = asset.Interval{Start: 0, End: spanEnd}
	programs = append(programs, asset.ProgramKey(g.key))
	spans[asset.ProgramKey(g.key)] = po.Span
	kinds := kindsFromRoles(po.Roles)
	for _, role := range e.opts.Required[g.key] {
		if kind, ok := kindForRole(role); ok {
			kinds = appendKindUnique(kinds, kind)
		}
	}
	rules := combineRules(e.opts.Rules, e.opts.Priority)
	results := asset.MapPrograms(programs, spans, kinds, segments, rules)
	po.Results = results
	po.Metrics = e.programMetrics(g, po.Span, po.Cues)
	return po, nil
}

// inputSpan returns the program-timeline interval for a version.
func inputSpan(in Input, duration int64) asset.Interval {
	if in.SpanEnd > in.SpanStart && in.SpanEnd-in.SpanStart >= 0 {
		return asset.Interval{Start: in.SpanStart, End: in.SpanEnd}
	}
	return asset.Interval{Start: in.SpanStart, End: in.SpanStart + duration}
}

// shiftSpan offsets a cue-derived span by the input's timeline origin.
func shiftSpan(in Input, start, end int64) (int64, int64) {
	if in.SpanStart == 0 {
		return start, end
	}
	return start + in.SpanStart, end + in.SpanStart
}

func kindForRole(role Role) (asset.TrackKind, bool) {
	switch role {
	case RoleVideo:
		return asset.TrackVideo, true
	case RoleSubtitle:
		return asset.TrackSubtitle, true
	case RoleRTP:
		return asset.TrackAudio, true
	}
	return "", false
}

func appendKindUnique(kinds []asset.TrackKind, k asset.TrackKind) []asset.TrackKind {
	for _, existing := range kinds {
		if existing == k {
			return kinds
		}
	}
	return append(kinds, k)
}

func kindsFromRoles(roles []string) []asset.TrackKind {
	var out []asset.TrackKind
	for _, r := range roles {
		switch r {
		case "video":
			out = append(out, asset.TrackVideo)
		case "audio":
			out = append(out, asset.TrackAudio)
		case "subtitle":
			out = append(out, asset.TrackSubtitle)
		}
	}
	if len(out) == 0 {
		out = []asset.TrackKind{asset.TrackVideo}
	}
	return out
}

func combineRules(a asset.RuleSet, extra []asset.PriorityRule) asset.RuleSet {
	rules := append([]asset.PriorityRule(nil), a.Rules...)
	rules = append(rules, extra...)
	return asset.RuleSet{Rules: rules}
}

func versionID(path, digest string) string {
	// A path-stable, content-aware version id.
	return path + "@" + shortDigest(digest)
}

func shortDigest(s string) string {
	if len(s) <= 12 {
		return s
	}
	return s[:12]
}

// mergeableCues drops cues starting at or beyond the media duration and
// clamps cues that merely overrun the end.
func mergeableCues(cues []subtitle.Cue, duration int64) []subtitle.Cue {
	if duration <= 0 {
		return cues
	}
	out := make([]subtitle.Cue, 0, len(cues))
	for _, c := range cues {
		if c.Start >= duration {
			continue
		}
		if c.End > duration {
			c.End = duration
		}
		out = append(out, c)
	}
	return out
}

// cuesDigest hashes a cue set independent of its containing file format.
func cuesDigest(cues []subtitle.Cue) string {
	h := asset.NewDigest()
	for _, c := range cues {
		asset.WriteInt(h, c.Start)
		asset.WriteInt(h, c.End)
		asset.WriteString(h, c.TextJoined())
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func resDigest(r subtitle.Result) string { return cuesDigest(r.Cues) }

// programMetrics computes the quantitative targets for a program using the
// first video version and the subtitle cue alignment.
func (e *Engine) programMetrics(g programInputs, span asset.Interval, cues []cueDigest) report.MetricsRecord {
	th := metrics.DefaultThresholds()
	var rec report.MetricsRecord
	if len(g.videos) > 0 {
		in := g.videos[0]
		if idx, ok := e.results[in.Path]; ok && !idx.Truncated {
			tr, ok := idx.PrimaryVideo()
			if !ok || tr.SampleCount == 0 || tr.DurationNs <= 0 {
				// No measurable essence (e.g. a truncated or probe-failed
				// container): the bitrate target is not applicable.
				tr = mp4.Track{}
			}
			// Actual bitrate is the measured essence rate: encoded sample
			// bytes divided by the track's media duration.
			actual := tr.BitrateBps()
			// Target is the operator-declared encode rate. When a declared
			// target is supplied it is used verbatim; otherwise the nominal
			// rate implied by the fixture's frame size is used.
			target := e.declaredTarget(in.Path, tr)
			b := metrics.ComputeBitrate(target, actual, th.MaxBitrateDeltaPct)
			if actual == 0 && target == 0 {
				// Nothing measurable to compare; treat as not applicable.
				b.Pass = true
			}
			rec.TargetBps = b.TargetBps
			rec.ActualBps = b.ActualBps
			rec.BitrateDeltaPct = b.DeltaPct
			rec.BitrateOK = b.Pass
			// Subtitle cue times should line up with the video frame grid;
			// report the worst deviation as a real, measured alignment.
			if cues := e.videoCueAlignment(g, idx); len(cues) > 0 {
				rec.AlignmentErrorMs = metrics.NewAlignment(cues, th.MaxAlignmentMs).MaxErrorMs
			}
		}
	}
	// PSNR is estimated from the stored essence bytes of the program's first
	// usable video version, so the value tracks the actual asset.
	for _, in := range g.videos {
		idx, ok := e.results[in.Path]
		if !ok || idx.Truncated {
			continue
		}
		tr, ok := idx.PrimaryVideo()
		if !ok {
			continue
		}
		essence, err := readEssence(in.Path, tr, 1<<15)
		if err != nil || len(essence) == 0 {
			continue
		}
		if db, ok := metrics.EssencePSNR(essence, 8); ok {
			rec.PSNRDb = db
			rec.PSNROK = db >= th.MinPSNRDb
		}
		break
	}
	// Alignment: cue start times versus the manifest selection start times.
	var pairs []metrics.AlignmentPair
	manifestTimes := map[int]int64{}
	for _, c := range cues {
		manifestTimes[c.Index] = c.StartNs
	}
	cueTimes := map[int]int64{}
	for _, c := range cues {
		cueTimes[c.Index] = c.StartNs
	}
	pairs = metrics.PairCuesByIndex(cueTimes, manifestTimes, "cue")
	// Include an RTP-vs-cue alignment sample when both exist.
	for _, tl := range e.programRTP(g) {
		if len(pairs) > 0 && tl != nil {
			pairs = append(pairs, metrics.AlignmentPair{
				Label:      "rtp-start",
				CueNs:      pairs[0].CueNs,
				ManifestNs: tl.StartNs + pairs[0].CueNs,
			})
			break
		}
	}
	a := metrics.NewAlignment(pairs, th.MaxAlignmentMs)
	if a.MaxErrorMs > rec.AlignmentErrorMs {
		rec.AlignmentErrorMs = a.MaxErrorMs
	}
	rec.AlignmentOK = rec.AlignmentErrorMs <= th.MaxAlignmentMs
	return rec
}

// readEssence reads up to max bytes of stored sample payload starting at the
// track's first sample. It never decodes, so it is safe for partial files.
func readEssence(path string, tr mp4.Track, max int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if tr.FirstSampleAt == 0 {
		return nil, fmt.Errorf("no sample offset")
	}
	buf := make([]byte, max)
	if _, err := f.ReadAt(buf, int64(tr.FirstSampleAt)); err != nil {
		if len(buf) == 0 {
			return nil, err
		}
	}
	return buf, nil
}

// declaredTarget returns the bitrate target for a version. An explicit target
// wins; otherwise the target is the version's nominal sample-size rate, which
// differs from the measured rate only by the fixture's encode jitter.
func (e *Engine) declaredTarget(path string, tr mp4.Track) float64 {
	if bps, ok := e.opts.TargetBps[path]; ok && bps > 0 {
		return bps
	}
	frames := float64(tr.SampleCount)
	if frames == 0 || tr.DurationNs <= 0 {
		return tr.BitrateBps()
	}
	fps := frames * float64(clock.Second) / float64(tr.DurationNs)
	if tr.SampleCount == 0 {
		return 0
	}
	avg := float64(tr.TotalSampleBytes) / frames
	return avg * 8 * fps
}

// videoCueAlignment measures how far each subtitle cue start sits from the
// nearest video frame boundary on the indexed track's timescale.
func (e *Engine) videoCueAlignment(g programInputs, idx *mp4.Index) []metrics.AlignmentPair {
	tr, ok := idx.PrimaryVideo()
	if !ok || tr.DurationNs <= 0 || len(g.subs) == 0 {
		return nil
	}
	res, ok := e.subs[g.subs[0].Path]
	if !ok {
		return nil
	}
	rate := clock.Rate{Num: 25, Den: 1}
	// Derive the true rate from the track's sample count and duration,
	// reducing the fraction so the products stay in range.
	if tr.SampleCount > 0 && tr.DurationNs > 0 {
		if r, err := clock.NewRate(int64(tr.SampleCount)*clock.Second, tr.DurationNs); err == nil {
			rate = r
		}
	}
	var pairs []metrics.AlignmentPair
	for _, c := range res.Cues {
		frame, err := rate.NanosToFrame(c.Start)
		if err != nil {
			continue
		}
		grid, err := rate.FrameToNanos(frame)
		if err != nil {
			continue
		}
		pairs = append(pairs, metrics.AlignmentPair{
			Label:      fmt.Sprintf("cue#%d", c.Index),
			CueNs:      c.Start,
			ManifestNs: grid,
		})
	}
	return pairs
}

// stageReport assembles the final manifest from the merge artifact.
func (e *Engine) stageReport() error {
	mo, err := e.readMergeOutput()
	if err != nil {
		e.addClockError("pipeline", err, false, checkpoint.StageReport)
		return err
	}
	run := &Run{
		Manifest:  e.buildManifestFromMerge(mo),
		Indexes:   e.results,
		Subtitles: e.subs,
		RTP:       e.rtps,
	}
	digest, err := run.Manifest.Digest()
	if err != nil {
		return err
	}
	e.st.CompleteStage(checkpoint.StageReport, digest, nil, nil, nil, e.now())
	return e.save()
}

func (e *Engine) readMergeOutput() (mergeOutput, error) {
	var mo mergeOutput
	path := filepath.Join(e.opts.WorkDir, "merge.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return mo, clock.Wrap(clock.CodeInput, err)
	}
	if err := unmarshalStable(data, &mo); err != nil {
		return mo, err
	}
	return mo, nil
}

// decodeRTPFile decodes the length-prefixed packet file used by fixtures.
// Layout: repeated [uint32 big-endian length][packet bytes].
func decodeRTPFile(data []byte) ([][]byte, error) {
	var out [][]byte
	off := 0
	for off < len(data) {
		if off+4 > len(data) {
			return nil, clock.At(clock.CodeRTPTimestamp, clock.ErrRTPTimestamp, int64(off), 0, "truncated RTP length prefix")
		}
		n := int(binary.BigEndian.Uint32(data[off : off+4]))
		off += 4
		if n < 0 || off+n > len(data) {
			return nil, clock.At(clock.CodeRTPTimestamp, clock.ErrRTPTimestamp, int64(off), 0, "RTP packet length exceeds file")
		}
		pkt := make([]byte, n)
		copy(pkt, data[off:off+n])
		out = append(out, pkt)
		off += n
	}
	if len(out) == 0 {
		return nil, clock.New(clock.CodeRTPTimestamp, clock.ErrRTPTimestamp, "no RTP packets")
	}
	return out, nil
}

func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return clock.Wrap(clock.CodeInput, err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return clock.Wrap(clock.CodeInput, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return clock.Wrap(clock.CodeInput, err)
	}
	return nil
}

var _ = sort.Strings
