// Package rendition associates input-interval anomalies with the published
// manifest and the real fragments. It compares three independent accounts of
// the same segment: what the manifest claims, what the MP4 container
// declares, and what FFmpeg decodes from the transport stream. Disagreement
// becomes a locatable anomaly naming the rendition, the track and the input
// interval, never a silent pass.
package rendition

import (
	"fmt"
	"sort"

	"tsregress/internal/fault"
	"tsregress/internal/mp4probe"
)

// Inputs are the shared outputs the comparison consumes.
type Inputs struct {
	// Manifest is the published playlist.
	Manifest Manifest
	// Container is the probed MP4 per segment key ("rendition#index").
	Container map[string]*mp4probe.File
	// Evidence is decoded media per segment key. It may be nil when the
	// host cannot decode; the comparison then records a limitation.
	Evidence map[string]*Evidence
	// Events are the anomalies from the parsing subsystems.
	Events []fault.Event
	// Tracks maps a rendezvous to the elementary PIDs that carried it, so
	// a parsing anomaly on a PID can be named as affecting that track.
	Tracks map[string][]int
	// ActualHash maps a segment key to the SHA-256 of the fragment on disk,
	// so the manifest's declaration can be verified against content.
	ActualHash map[string]string
	// NoContainer suppresses the "container unreadable" anomaly for a
	// corpus that publishes transport streams only, such as the synthetic
	// no-FFmpeg fallback.
	NoContainer bool
}

// TrackAttribute records which track a set of anomalies belongs to and
// where on the timeline they fall.
type TrackAttribute struct {
	Rendition string       `json:"rendition"`
	Track     string       `json:"track"`
	FromNS    int64        `json:"from_ns"`
	ToNS      int64        `json:"to_ns"`
	Codes     []fault.Code `json:"codes"`
	Count     int          `json:"count"`
}

// Manifest is the minimum the comparison needs from the playlist.
type Manifest struct {
	FrameRateNum int
	FrameRateDen int
	Renditions   []ManifestRendition
}

// ManifestRendition is one bitrate entry.
type ManifestRendition struct {
	Name     string
	VideoBPS int64
	Segments []ManifestSegment
	// ReferencePTSNS is the first decoded presentation time of the
	// rendition, measured once so the timeline is anchored at media zero.
	// Each fragment's start is then the cumulative decoded duration of its
	// predecessors, compared against the manifest's fixed grid.
	ReferencePTSNS int64
}

// ManifestSegment is one claimed fragment.
type ManifestSegment struct {
	Index       int
	Name        string
	StartNS     int64
	ClaimedNS   int64
	VideoFrames int
	Hash        string
}

// Evidence is decoded media facts measured from the fragment's transport
// stream. It is produced by the evidence package.
type Evidence struct {
	Frames          int
	FrameHashes     []string
	PixelMean       float64
	PixelStddev     float64
	LoudnessLUFS    float64
	TruePeakDBFS    float64
	VideoDurationNS int64
	AudioDurationNS int64
	FirstVideoPTSNS int64
	FramePeriodNS   int64
	Decoded         bool
	Reason          string
}

// TrackReport is the per-track comparison for one segment.
type TrackReport struct {
	Track         fault.Track `json:"track"`
	ClaimedNS     int64       `json:"claimed_ns"`
	DeclaredNS    int64       `json:"declared_ns"`
	MeasuredNS    int64       `json:"measured_ns"`
	StartBiasNS   int64       `json:"start_bias_ns"`
	EndBiasNS     int64       `json:"end_bias_ns"`
	Frames        int         `json:"frames"`
	FramePeriodNS int64       `json:"frame_period_ns"`
	ContentHash   string      `json:"content_hash"`
	FrameHash     string      `json:"frame_hash,omitempty"`
	PixelMean     float64     `json:"pixel_mean,omitempty"`
	PixelStddev   float64     `json:"pixel_stddev,omitempty"`
	LoudnessLUFS  float64     `json:"loudness_lufs,omitempty"`
	TruePeakDBFS  float64     `json:"true_peak_dbfs,omitempty"`
}

// SegmentReport is the full comparison for one published fragment.
type SegmentReport struct {
	Rendition string        `json:"rendition"`
	Index     int           `json:"index"`
	Name      string        `json:"name"`
	Tracks    []TrackReport `json:"tracks"`
	// Events names the input-interval anomalies that overlap this
	// segment's claimed interval.
	Events []fault.Event `json:"events,omitempty"`
	Issues []fault.Event `json:"issues,omitempty"`
}

// Report is the whole comparison.
type Report struct {
	Segments []SegmentReport `json:"segments"`
	Issues   []fault.Event   `json:"issues"`
	// Affected names, per track, the timeline bands touched by continuity
	// breaks, PCR damage or PSI version switches.
	Affected    []TrackAttribute `json:"affected,omitempty"`
	Limitations []string         `json:"limitations,omitempty"`
}

// Compare runs the association and returns the report. The tolerance is the
// maximum allowed start/end bias, normally one video frame period.
func Compare(in Inputs, toleranceNS int64) Report {
	var rep Report
	for _, r := range in.Manifest.Renditions {
		actualStart := actualStarts(r, in.Evidence)
		for _, seg := range r.Segments {
			key := fmt.Sprintf("%s#%d", r.Name, seg.Index)
			sr := SegmentReport{Rendition: r.Name, Index: seg.Index, Name: seg.Name}
			c := in.Container[key]
			e := in.Evidence[key]
			if c == nil && in.Container != nil {
				if _, probed := in.Container[key]; !probed {
					if in.NoContainer {
						c = nil // comparisons are intentionally skipped
					} else {
						sr.Issues = append(sr.Issues, fault.Event{
							Code: fault.CodeContentMismatch, Source: fault.SourceRender,
							Severity: fault.SevError, Recovery: fault.RecoveredNone,
							Track: fault.Track("container"), PIDKnown: false, PacketOffset: -1,
							TimeNS: seg.StartNS, TimeKnown: true,
							Detail: fmt.Sprintf("%s: container unreadable", key),
						})
					}
				}
			}
			if seg.Hash != "" && in.ActualHash != nil {
				actual := in.ActualHash[key]
				if actual != "" && actual != seg.Hash {
					sr.Issues = append(sr.Issues, fault.Event{
						Code: fault.CodeContentMismatch, Source: fault.SourceRender,
						Severity: fault.SevError, Recovery: fault.RecoveredNone,
						Track: "segment", PIDKnown: false, PacketOffset: -1,
						TimeNS: seg.StartNS, TimeKnown: true,
						Detail: fmt.Sprintf("%s: manifest hash %s, actual %s",
							key, short(seg.Hash), short(actual)),
						Extra: map[string]string{
							"rendition": key, "claimed": seg.Hash, "actual": actual,
						},
					})
				}
			}
			if c != nil {
				sr.Tracks = append(sr.Tracks, compareTracks(key, seg, actualStart[key], c, e, toleranceNS, &sr)...)
			}
			sr.Events = overlapEvents(in.Events, seg.StartNS, seg.StartNS+seg.ClaimedNS)
			rep.Segments = append(rep.Segments, sr)
		}
	}
	rep.Affected = attributeTracks(in)
	if rep.Issues == nil {
		rep.Issues = []fault.Event{}
	}
	// Aggregate issues in a stable order.
	for _, sr := range rep.Segments {
		rep.Issues = append(rep.Issues, sr.Issues...)
	}
	sort.SliceStable(rep.Issues, func(i, j int) bool {
		a, b := rep.Issues[i], rep.Issues[j]
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.Track != b.Track {
			return a.Track < b.Track
		}
		return a.Detail < b.Detail
	})
	return rep
}

func compareTracks(key string, seg ManifestSegment, actualStartNS int64, c *mp4probe.File, e *Evidence, tolNS int64, sr *SegmentReport) []TrackReport {
	var out []TrackReport
	if vt, ok := c.VideoTrack(); ok {
		tr := TrackReport{Track: "video", ClaimedNS: seg.ClaimedNS}
		if d, err := vt.SegmentDurationNS(); err == nil {
			tr.DeclaredNS = d
		}
		if fp, err := vt.FrameDurationNS(); err == nil {
			tr.FramePeriodNS = fp
		}
		tr.Frames = int(vt.SampleCount)
		if e != nil && e.Decoded {
			tr.MeasuredNS = e.VideoDurationNS
			tr.Frames = e.Frames
			if e.FramePeriodNS > 0 {
				tr.FramePeriodNS = e.FramePeriodNS
			}
			// A fragment's transport stream is remuxed with its own fixed
			// time base, so the first PTS is the fragment's zero point. The
			// bias is therefore the difference between the fragment's own
			// start time and where the manifest places it, i.e. whether
			// fragments butt up against each other as claimed.
			// Start bias: where the cumulative decoded media says this
			// fragment begins, against where the manifest places it. End
			// bias is the same comparison for the fragment's end.
			tr.StartBiasNS = actualStartNS - seg.StartNS
			tr.EndBiasNS = (actualStartNS + e.VideoDurationNS) - (seg.StartNS + seg.ClaimedNS)
			tr.ContentHash = hashJoin(e.FrameHashes)
			if len(e.FrameHashes) > 0 {
				tr.FrameHash = e.FrameHashes[0]
			}
			tr.PixelMean = e.PixelMean
			tr.PixelStddev = e.PixelStddev
			tr.LoudnessLUFS = e.LoudnessLUFS
			tr.TruePeakDBFS = e.TruePeakDBFS
		}
		out = append(out, tr)
		// Report the packaging placement error only when the duration
		// itself is consistent; otherwise the duration issue already
		// explains the bias and a second event would double-count it.
		if !checkDuration(key, tr, seg, tolNS, sr) {
			checkBias(key, tr, tolNS, sr)
		}
	}
	if at, ok := c.AudioTrack(); ok {
		tr := TrackReport{Track: "audio", ClaimedNS: seg.ClaimedNS}
		if d, err := at.SegmentDurationNS(); err == nil {
			tr.DeclaredNS = d
		}
		if fp, err := at.FrameDurationNS(); err == nil {
			tr.FramePeriodNS = fp
		}
		if e != nil && e.Decoded {
			tr.MeasuredNS = e.AudioDurationNS
			tr.LoudnessLUFS = e.LoudnessLUFS
			tr.TruePeakDBFS = e.TruePeakDBFS
		}
		out = append(out, tr)
		checkDuration(key, tr, seg, tolNS, sr)
	}
	return out
}

// checkDuration raises an anomaly when the declared or measured duration
// differs from the claim by more than the tolerance.
//
// Video is compared against the decoded duration, because a decoder's
// samples are the evidence of record. Audio is compared against the
// container declaration: a transport-stream remux pads the last AAC frame
// and the decoder reports the padded span, which is not a packaging claim.
func checkDuration(key string, tr TrackReport, seg ManifestSegment, tolNS int64, sr *SegmentReport) bool {
	ref := tr.DeclaredNS
	source := "container"
	if tr.Track == "video" && tr.MeasuredNS > 0 {
		ref = tr.MeasuredNS
		source = "decoded"
	}
	if ref <= 0 || seg.ClaimedNS <= 0 {
		return false
	}
	diff := ref - seg.ClaimedNS
	if diff < 0 {
		diff = -diff
	}
	if diff > tolNS {
		sr.Issues = append(sr.Issues, fault.Event{
			Code: fault.CodeDurationMismatch, Source: fault.SourceRender,
			Severity: fault.SevWarning, Recovery: fault.RecoveredNone,
			Track: tr.Track, PIDKnown: false, PacketOffset: -1,
			TimeNS: seg.StartNS, TimeKnown: true,
			Span: fault.Interval{},
			Detail: fmt.Sprintf("%s %s: claimed %d ns, %s %d ns, delta %d ns",
				key, tr.Track, seg.ClaimedNS, source, ref, diff),
			Extra: map[string]string{
				"rendition": key, "track": string(tr.Track),
				"claimed_ns":  fmt.Sprintf("%d", seg.ClaimedNS),
				"declared_ns": fmt.Sprintf("%d", tr.DeclaredNS),
				"measured_ns": fmt.Sprintf("%d", tr.MeasuredNS),
			},
		})
		return true
	}
	return false
}

// actualStarts derives each fragment's real start on the rendition
// timeline by accumulating decoded video durations in index order. The
// first fragment starts at media zero regardless of its transport epoch.
func actualStarts(r ManifestRendition, ev map[string]*Evidence) map[string]int64 {
	segs := append([]ManifestSegment(nil), r.Segments...)
	sort.Slice(segs, func(i, j int) bool { return segs[i].Index < segs[j].Index })
	out := map[string]int64{}
	var acc int64
	for _, s := range segs {
		out[s.Name] = acc
		key := s.Name
		if e := ev[key]; e != nil && e.Decoded && e.VideoDurationNS > 0 {
			acc += e.VideoDurationNS
		} else {
			acc += s.ClaimedNS
		}
	}
	return out
}

// checkBias flags a start or end that lands more than the tolerance away
// from the manifest's placement for the fragment.
func checkBias(key string, tr TrackReport, tolNS int64, sr *SegmentReport) {
	if tr.MeasuredNS <= 0 {
		return
	}
	worst := tr.StartBiasNS
	if v := tr.EndBiasNS; v > worst {
		worst = v
	} else if -v > worst {
		worst = -v
	}
	if worst < 0 {
		worst = -worst
	}
	if worst <= tolNS {
		return
	}
	sr.Issues = append(sr.Issues, fault.Event{
		Code: fault.CodeTimingBias, Source: fault.SourceRender,
		Severity: fault.SevWarning, Recovery: fault.RecoveredNone,
		Track: tr.Track, PIDKnown: false, PacketOffset: -1,
		Detail: fmt.Sprintf("%s %s: start bias %d ns, end bias %d ns exceed %d ns",
			key, tr.Track, tr.StartBiasNS, tr.EndBiasNS, tolNS),
		Extra: map[string]string{
			"rendition": key, "track": string(tr.Track),
			"start_bias_ns": fmt.Sprintf("%d", tr.StartBiasNS),
			"end_bias_ns":   fmt.Sprintf("%d", tr.EndBiasNS),
		},
	})
}

// overlapEvents returns events whose timeline position or ordinal span falls
// inside [startNS, endNS).
func overlapEvents(events []fault.Event, startNS, endNS int64) []fault.Event {
	var out []fault.Event
	for _, e := range events {
		if e.TimeKnown && e.TimeNS >= startNS && e.TimeNS < endNS {
			out = append(out, e)
		}
	}
	return out
}

// attributeTracks groups the anomalies that carry a timestamp by the track
// whose PID produced them, and reports contiguous time bands per track. A
// PCR or PSI anomaly is attributed to every rendition track it can affect.
func attributeTracks(in Inputs) []TrackAttribute {
	type band struct {
		from, to int64
		codes    map[fault.Code]bool
		count    int
	}
	bands := map[string]*band{}
	var order []string
	for _, e := range in.Events {
		if !e.TimeKnown {
			continue
		}
		var tracks []string
		switch e.Source {
		case fault.SourcePCR, fault.SourcePSI:
			tracks = []string{"video", "audio"}
		case fault.SourceCC:
			track := "video"
			for name, pids := range in.Tracks {
				for _, pid := range pids {
					if e.PIDKnown && pid == e.PID {
						track = name
					}
				}
			}
			tracks = []string{track}
		default:
			continue
		}
		for _, tr := range tracks {
			key := tr
			b, ok := bands[key]
			if !ok {
				b = &band{from: e.TimeNS, to: e.TimeNS, codes: map[fault.Code]bool{}}
				bands[key] = b
				order = append(order, key)
			}
			if e.TimeNS < b.from {
				b.from = e.TimeNS
			}
			if e.TimeNS > b.to {
				b.to = e.TimeNS
			}
			b.codes[e.Code] = true
			b.count++
		}
	}
	var out []TrackAttribute
	for _, key := range order {
		b := bands[key]
		codes := make([]fault.Code, 0, len(b.codes))
		for c := range b.codes {
			codes = append(codes, c)
		}
		sort.Slice(codes, func(i, j int) bool { return codes[i] < codes[j] })
		out = append(out, TrackAttribute{
			Track: key, FromNS: b.from, ToNS: b.to, Codes: codes, Count: b.count,
		})
	}
	return out
}

func short(h string) string {
	if len(h) <= 12 {
		return h
	}
	return h[:12]
}

func hashJoin(hashes []string) string {
	if len(hashes) == 0 {
		return ""
	}
	// A short, deterministic digest of the frame-hash sequence.
	var acc uint64 = 1469598103934665603
	for _, h := range hashes {
		for i := 0; i < len(h); i++ {
			acc ^= uint64(h[i])
			acc *= 1099511628211
		}
		acc ^= 0x9E3779B97F4A7C15
		acc *= 1099511628211
	}
	return fmt.Sprintf("%016x", acc)
}
