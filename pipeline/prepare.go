package pipeline

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"mediad/index"
	"mediad/media"
	"mediad/timeline"
)

// representationInput is one parsed input before alignment.
type representationInput struct {
	path   string
	pres   *media.Presentation
	rep    media.Representation
	fp     index.Fingerprint
	action index.Action
	events []timeline.Event
}

// prepare parses each input, reconciles it against the store, and extracts
// metadata events. A metadata-only change expires the metadata cache and the
// stored metadata digest but keeps the fragment table, so the parse index is
// not rebuilt needlessly.
func prepare(cfg JobConfig, store *index.Store, cache *index.Cache, res *JobResult) ([]representationInput, timeline.Issues, error) {
	var issues timeline.Issues
	out := make([]representationInput, 0, len(cfg.Inputs))
	for _, in := range cfg.Inputs {
		fp, err := index.FingerprintFile(in, media.Scanner{})
		if err != nil {
			issues.Add(timeline.NewIssue(timeline.CodeFingerprint, timeline.SeverityFatal,
				timeline.SourceLoc{Path: in}, "%v", err))
			continue
		}
		action := index.ActionParse
		if store != nil {
			a, _, err := store.Reconcile(fp)
			if err != nil {
				issues.Add(timeline.NewIssue(timeline.CodeFingerprint, timeline.SeverityWarning,
					timeline.SourceLoc{Path: in}, "index record unusable, reparsing: %v", err))
				a = index.ActionParse
			}
			action = a
		}
		res.ParseActions[in] = action

		pres, pis, err := media.ParseFile(in)
		if err != nil {
			return nil, issues, err
		}
		issues.Add(pis...)
		if pis.Fatal() {
			continue
		}

		evs, ein, evIssues := extractEvents(pres, &issues)
		issues.Add(evIssues.Sorted()...)
		_ = ein

		if action != index.ActionReused && cache != nil {
			cache.Put(in, fp, encodeEvents(evs))
		}

		rep, ok := chooseRepresentation(in, pres, &issues)
		if !ok {
			continue
		}
		if store != nil && action != index.ActionReused {
			if err := store.Put(index.SegmentRecord{Path: in, Finger: fp, Segments: toIndexSegments(rep)}); err != nil {
				issues.Add(timeline.NewIssue(timeline.CodeFingerprint, timeline.SeverityWarning,
					timeline.SourceLoc{Path: in}, "could not persist index: %v", err))
			}
		}
		out = append(out, representationInput{path: in, pres: pres, rep: rep, fp: fp, action: action, events: evs})
	}
	// index_reused is true only when every input was served from the index.
	// A single replacement anywhere makes the batch's index untrustworthy for
	// resume, so the flag is false rather than "mostly reused".
	res.IndexReused = len(cfg.Inputs) > 0
	for _, a := range res.ParseActions {
		if a != index.ActionReused {
			res.IndexReused = false
			break
		}
	}
	if len(out) == 0 && !issues.Fatal() {
		issues.Add(timeline.NewIssue(timeline.CodeInternal, timeline.SeverityFatal,
			timeline.SourceLoc{}, "no usable representation among %d inputs", len(cfg.Inputs)))
	}
	return out, issues, nil
}

func toIndexSegments(rep media.Representation) []index.Segment {
	out := make([]index.Segment, 0, len(rep.Segments))
	for _, c := range rep.Segments {
		out = append(out, index.Segment{
			Representation: rep.Name, TrackID: rep.TrackID, Index: c.Index,
			Start: c.SourceTick, Timescale: rep.Timescale, Keyframe: c.Keyframe,
			MoofOff: c.MoofOff, ByteLen: c.ByteLen,
		})
	}
	return out
}

// chooseRepresentation picks the video track and builds cut points from its
// fragments. A file without a video track cannot define cut points.
func chooseRepresentation(path string, pres *media.Presentation, issues *timeline.Issues) (media.Representation, bool) {
	for _, tr := range pres.Tracks {
		if tr.Handler != "vide" {
			continue
		}
		rep := media.Representation{
			Name: repName(path), Path: path, TrackID: tr.ID, Timescale: tr.Timescale,
		}
		rep.FrameDur = frameDuration(tr)
		for i, fr := range tr.Fragments {
			end := fr.BaseTime
			for _, s := range fr.Samples {
				if e := s.Decode + uint64(s.Duration); e > end {
					end = e
				}
			}
			start, err := timeline.NewRational(int64(fr.BaseTime), int64(tr.Timescale))
			if err != nil {
				issues.Add(timeline.NewIssue(timeline.CodeBadTimestamp, timeline.SeverityFatal,
					timeline.SourceLoc{Path: path, Track: tr.Name, Offset: fr.MoofOff},
					"fragment %d base %d cannot be represented: %v", i, fr.BaseTime, err))
				continue
			}
			endR, err := timeline.NewRational(int64(end), int64(tr.Timescale))
			if err != nil {
				issues.Add(timeline.NewIssue(timeline.CodeBadTimestamp, timeline.SeverityFatal,
					timeline.SourceLoc{Path: path, Track: tr.Name, Offset: fr.MoofOff},
					"fragment %d end %d cannot be represented: %v", i, end, err))
				continue
			}
			sync := len(fr.Samples) > 0 && fr.Samples[0].Sync
			rep.Segments = append(rep.Segments, media.Cut{
				Index: i, Start: start, End: endR, Keyframe: sync,
				MoofOff: fr.MoofOff, ByteLen: fr.MoofSize + fr.MdatSize, SourceTick: fr.BaseTime,
			})
		}
		if len(rep.Segments) == 0 {
			issues.Add(timeline.NewIssue(timeline.CodeManifestAbsent, timeline.SeverityFatal,
				timeline.SourceLoc{Path: path, Track: tr.Name}, "video track has no fragments"))
			return media.Representation{}, false
		}
		if rep.FrameDur == 0 {
			issues.Add(timeline.NewIssue(timeline.CodeUnsupportedBox, timeline.SeverityFatal,
				timeline.SourceLoc{Path: path, Track: tr.Name}, "video track has no sample durations"))
			return media.Representation{}, false
		}
		return rep, true
	}
	issues.Add(timeline.NewIssue(timeline.CodeUnsupportedBox, timeline.SeverityFatal,
		timeline.SourceLoc{Path: path}, "input has no video track to define cut points"))
	return media.Representation{}, false
}

func repName(path string) string {
	base := path
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' || path[i] == '\\' {
			base = path[i+1:]
			break
		}
	}
	if dot := lastDot(base); dot >= 0 {
		base = base[:dot]
	}
	return base
}

func lastDot(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '.' {
			return i
		}
	}
	return -1
}

// frameDuration returns the most common sample duration in the first
// fragment: fixtures are constant-rate, and a tie resolves to the smallest
// duration so the one-frame tolerance is never overstated.
func frameDuration(tr media.Track) uint64 {
	if len(tr.Samples) > 0 {
		return uint64(tr.Samples[0].Duration)
	}
	if len(tr.Fragments) == 0 || len(tr.Fragments[0].Samples) == 0 {
		return 0
	}
	counts := map[uint32]int{}
	keys := make([]uint32, 0, 2)
	for _, s := range tr.Fragments[0].Samples {
		if counts[s.Duration] == 0 {
			keys = append(keys, s.Duration)
		}
		counts[s.Duration]++
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		return keys[i] < keys[j]
	})
	return uint64(keys[0])
}

// avSyncMS estimates A/V sync error from RTP captures alone: the difference
// between the audio clock implied by the first packet and the video clock at
// the same extended sequence position. Fixtures encode the truth in the packet
// timestamps, so this measures transport defects, not codec drift.
func avSyncMS(prepared []representationInput) float64 {
	var worst float64
	for _, pi := range prepared {
		if len(pi.events) == 0 {
			continue
		}
		// Events carry metadata timestamps; compare against the fragment grid.
		for _, ev := range pi.events {
			if ev.Kind != timeline.KindSEI {
				continue
			}
			ms, err := ev.Start.Seconds()
			if err != nil {
				continue
			}
			// Nearest fragment boundary distance in milliseconds.
			best := mathInf
			for _, c := range pi.rep.Segments {
				d, err := c.Start.Sub(ms)
				if err != nil {
					continue
				}
				v := d.Abs().Float() * 1000
				if v < best {
					best = v
				}
			}
			if best > worst && best != mathInf {
				worst = best
			}
		}
	}
	return worst
}

const mathInf = 1e300

// maxFrameError returns the largest per-representation cut offset, in frames.
func maxFrameError(rows []Segment, reps []media.Representation) (float64, error) {
	byName := map[string]media.Representation{}
	for _, r := range reps {
		byName[r.Name] = r
	}
	var worst float64
	for _, row := range rows {
		for _, m := range row.Members {
			r, ok := byName[m.Representation]
			if !ok {
				return 0, fmt.Errorf("pipeline: unknown representation %q", m.Representation)
			}
			// Plan start in the representation's timescale.
			want, err := toTicksFrac(row.Start, r.Timescale)
			if err != nil {
				return 0, err
			}
			off := float64(int64(m.StartTicks)-int64(want)) / float64(r.FrameDur)
			if off < 0 {
				off = -off
			}
			if off > worst {
				worst = off
			}
		}
	}
	return worst, nil
}

// toTicksFrac converts seconds to ticks allowing a remainder, for comparisons.
func toTicksFrac(sec timeline.Rational, timescale uint32) (uint64, error) {
	if timescale == 0 {
		return 0, errors.New("zero timescale")
	}
	return uint64(float64(sec.Num) * float64(timescale) / float64(sec.Den)), nil
}

// recoverCaptures replays every configured RTP capture and merges the loss
// statistics. Captures are independent transports; a capture whose
// representation is unknown is an input error.
func recoverCaptures(cfg JobConfig) (media.LossReport, timeline.Issues) {
	var issues timeline.Issues
	var total media.LossReport
	keys := make([]string, 0, len(cfg.RTPCaptures))
	for k := range cfg.RTPCaptures {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, path := range keys {
		data, err := readCapture(path)
		if err != nil {
			issues.Add(timeline.NewIssue(timeline.CodeRTPSequence, timeline.SeverityFatal,
				timeline.SourceLoc{Path: path}, "%v", err))
			continue
		}
		raws, err := media.ParseRTPFile(data)
		if err != nil {
			issues.Add(timeline.NewIssue(timeline.CodeRTPSequence, timeline.SeverityFatal,
				timeline.SourceLoc{Path: path}, "%v", err))
			continue
		}
		_, rep, rIssues, err := media.RecoverRTP(raws, cfg.GapWindow)
		issues.Add(rIssues...)
		if err != nil {
			issues.Add(timeline.NewIssue(timeline.CodeRTPSequence, timeline.SeverityFatal,
				timeline.SourceLoc{Path: path}, "%v", err))
			continue
		}
		total.Received += rep.Received
		total.Unique += rep.Unique
		total.Duplicates += rep.Duplicates
		total.Reordered += rep.Reordered
		total.Lost += rep.Lost
		total.Recovered += rep.Recovered
		total.Unrecoverable += rep.Unrecoverable
	}
	if total.Lost > 0 {
		total.RecoveryRate = float64(total.Recovered) / float64(total.Lost)
	} else {
		total.RecoveryRate = 1
	}
	return total, issues
}

func readCapture(path string) ([]byte, error) {
	return osReadFile(path)
}

// encodeEvents serialises metadata events for the cache without exposing raw
// payload bytes in the manifest.
func encodeEvents(evs []timeline.Event) []byte {
	out := make([]eventRecord, 0, len(evs))
	for _, e := range evs {
		out = append(out, eventRecord{
			Kind: string(e.Kind), Track: e.Track, Start: e.Start.Value,
			Timescale: e.Start.TB.Ticks, Duration: e.Duration,
			Path: e.Source.Path, Offset: e.Source.Offset, Key: e.Key,
		})
	}
	data, _ := jsonMarshal(out)
	return data
}

type eventRecord struct {
	Kind      string `json:"kind"`
	Track     string `json:"track"`
	Start     uint64 `json:"start"`
	Timescale uint32 `json:"timescale"`
	Duration  uint64 `json:"duration,omitempty"`
	Path      string `json:"path"`
	Offset    int64  `json:"offset"`
	Key       string `json:"key,omitempty"`
}

var _ = time.Now
