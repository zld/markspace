// Package repair turns raw source clocks into a single continuous output
// timeline. Every change is emitted with its original byte offset and raw
// nanosecond reading so the correction can be audited.
package repair

import (
	"fmt"

	"avpipe/internal/model"
	"avpipe/internal/scan"
)

// Kind classifies a boundary observation.
type Kind string

const (
	KindNone         Kind = "none"
	KindClockWrap    Kind = "clock_wrap"
	KindSourceSwitch Kind = "source_switch"
	KindInvalid      Kind = "invalid_timestamp"
)

// Correction is one boundary correction with its evidence.
type Correction struct {
	Track       int               `json:"track"`
	Sample      int               `json:"sample"`
	Kind        Kind              `json:"kind"`
	RawNS       int64             `json:"raw_ns"`
	CorrectedNS int64             `json:"corrected_ns"`
	OffsetNS    int64             `json:"offset_ns"`
	InputOffset int64             `json:"input_offset"`
	Source      model.SourceClock `json:"source"`
	Recoverable bool              `json:"recoverable"`
	StopTrack   bool              `json:"stop_track,omitempty"`
	Evidence    string            `json:"evidence"`
}

// SampleTime is a sample with its repaired position.
type SampleTime struct {
	Sample      scan.Sample
	CorrectedNS int64
	OffsetNS    int64
	DurationNS  int64
}

// EndNS is the corrected end of the sample's presentation.
func (s SampleTime) EndNS() int64 { return s.CorrectedNS + s.DurationNS }

// TrackResult is the repair outcome for one track.
type TrackResult struct {
	ID          int
	Kind        string
	Samples     []SampleTime
	Corrections []Correction
	Issues      []model.Issue
	Stopped     bool
	StoppedAt   int
	StopIssue   *model.Issue
	Truncated   int
}

// Report aggregates every track.
type Report struct {
	Tracks      []TrackResult
	Corrections []Correction
	Issues      []model.Issue
	Repairable  int
}

// maxForwardNS is the largest forward clock jump accepted without evidence.
// Anything larger is an illegal timestamp that cannot be attributed to a
// 32-bit wrap (which always manifests as a backward jump).
const maxForwardNS = model.NanoPerSecond

// Repair applies wrap and source-switch corrections to every indexed track.
func Repair(idx *scan.Index) *Report {
	rep := &Report{}
	for i := range idx.Tracks {
		tr := repairTrack(&idx.Tracks[i], idx.Plan.Timescale)
		rep.Tracks = append(rep.Tracks, tr)
		rep.Corrections = append(rep.Corrections, tr.Corrections...)
		rep.Issues = append(rep.Issues, tr.Issues...)
		for _, c := range tr.Corrections {
			if c.Recoverable && (c.Kind == KindClockWrap || c.Kind == KindSourceSwitch) {
				rep.Repairable++
			}
		}
	}
	return rep
}

// TrackByID returns a repair result, or nil.
func (r *Report) TrackByID(id int) *TrackResult {
	for i := range r.Tracks {
		if r.Tracks[i].ID == id {
			return &r.Tracks[i]
		}
	}
	return nil
}

func repairTrack(t *scan.Track, timescale uint32) TrackResult {
	res := TrackResult{ID: t.ID, Kind: t.Kind}
	wrapNS, wrapErr := model.WrapSpanNS(timescale)
	if wrapErr != nil {
		issue := model.Issue{Code: model.CodeInvalidTimescale, Track: t.ID, Offset: 0,
			Recoverable: false, StopTrack: true, Message: wrapErr.Error()}
		res.Issues = append(res.Issues, issue)
		res.Stopped, res.StopIssue = true, &issue
		return res
	}
	// corrected timelines are track-local: the first usable sample defines the
	// epoch. A raw clock may legitimately start near the 32-bit wrap point.
	var offsetNS int64
	haveEpoch := false
	var prev *SampleTime
	for i := range t.Samples {
		s := t.Samples[i]
		if s.RawNS < 0 {
			issue := model.Issue{Code: model.CodeInvalidTimestamp, Track: t.ID, Offset: s.InputOffset,
				Recoverable: false, StopTrack: true,
				Message: fmt.Sprintf("sample %d has no mappable clock reading", s.Index)}
			res.Issues = append(res.Issues, issue)
			res.Stopped, res.StoppedAt, res.StopIssue = true, s.Index, &issue
			res.Corrections = append(res.Corrections, Correction{
				Track: t.ID, Sample: s.Index, Kind: KindInvalid, RawNS: s.RawNS,
				InputOffset: s.InputOffset, Source: s.Clock, Recoverable: false, StopTrack: true,
				Evidence: "clock reading is not representable in nanoseconds",
			})
			break
		}
		if s.Truncated {
			res.Truncated++
			res.Issues = append(res.Issues, model.Issue{
				Code: model.CodeTruncatedSample, Track: t.ID, Offset: s.InputOffset, RawNS: s.RawNS,
				Recoverable: true,
				Message:     fmt.Sprintf("sample %d truncated; %d of %d bytes available", s.Index, s.AvailSize, s.Size),
			})
		}
		if !haveEpoch {
			offsetNS = -s.RawNS
			haveEpoch = true
		}
		if prev != nil {
			stepNS := prev.DurationNS
			if stepNS <= 0 {
				stepNS, _ = model.TicksToNS(int64(s.DurationTicks), timescale)
			}
			corr, newOffset, stop := classify(prev, &s, stepNS, wrapNS, offsetNS)
			if corr != nil {
				res.Corrections = append(res.Corrections, *corr)
			}
			if stop {
				issue := model.Issue{Code: model.CodeInvalidTimestamp, Track: t.ID, Offset: s.InputOffset,
					RawNS: s.RawNS, Recoverable: false, StopTrack: true,
					Message: corr.Evidence}
				res.Issues = append(res.Issues, issue)
				res.Stopped, res.StoppedAt, res.StopIssue = true, s.Index, &issue
				break
			}
			offsetNS = newOffset
		}
		durNS, err := model.TicksToNS(int64(s.DurationTicks), timescale)
		if err != nil {
			issue := model.Issue{Code: model.CodeInvalidTimestamp, Track: t.ID, Offset: s.InputOffset,
				RawNS: s.RawNS, Recoverable: false, StopTrack: true,
				Message: fmt.Sprintf("sample %d duration: %v", s.Index, err)}
			res.Issues = append(res.Issues, issue)
			res.Stopped, res.StoppedAt, res.StopIssue = true, s.Index, &issue
			break
		}
		st := SampleTime{Sample: s, CorrectedNS: s.RawNS + offsetNS, OffsetNS: offsetNS, DurationNS: durNS}
		res.Samples = append(res.Samples, st)
		prev = &res.Samples[len(res.Samples)-1]
	}
	return res
}

// classify inspects the jump from prev to cur. It returns a correction, the
// offset to carry forward, and whether the track must stop.
func classify(prev *SampleTime, cur *scan.Sample, stepNS, wrapNS, offsetNS int64) (*Correction, int64, bool) {
	deltaTicks := cur.RawTicks - prev.Sample.RawTicks
	deltaNS := cur.RawNS - prev.Sample.RawNS
	ssrcChanged := prev.Sample.RTPSSRC != 0 && cur.RTPSSRC != 0 && prev.Sample.RTPSSRC != cur.RTPSSRC
	base := Correction{Track: cur.Track, Sample: cur.Index, RawNS: cur.RawNS, InputOffset: cur.InputOffset, Source: cur.Clock}

	// A changed SSRC is direct evidence of a new source, even when the jump is
	// wrap-scale: switching from a clock past 2^31 to a fresh near-zero clock
	// otherwise looks exactly like a wrap. The switch must be classified
	// before the wrap heuristic.
	if ssrcChanged {
		want := prev.CorrectedNS + stepNS
		offsetNS = want - cur.RawNS
		base.Kind = KindSourceSwitch
		base.CorrectedNS = want
		base.OffsetNS = offsetNS
		base.Recoverable = true
		base.Evidence = fmt.Sprintf("delta_ticks=%d; ssrc %d->%d; rebased to previous corrected end",
			deltaTicks, prev.Sample.RTPSSRC, cur.RTPSSRC)
		return &base, offsetNS, false
	}

	if deltaTicks < 0 && -deltaTicks > (1<<31) {
		// Backward jump larger than half the 32-bit space: a clock wrap. Verify
		// the unwrapped reading lands one nominal step after the previous one.
		expected := prev.Sample.RawNS + stepNS
		unwrapped := cur.RawNS + wrapNS
		slack := stepNS
		if slack < model.NanoPerSecond/100 {
			slack = model.NanoPerSecond / 100
		}
		if abs64(unwrapped-expected) > slack {
			base.Kind = KindInvalid
			base.Recoverable = false
			base.StopTrack = true
			base.Evidence = fmt.Sprintf("backward jump of %d ns cannot be explained by one 32-bit wrap: unwrapped=%d expected=%d",
				-deltaNS, unwrapped, expected)
			return &base, offsetNS, true
		}
		offsetNS += wrapNS
		base.Kind = KindClockWrap
		base.CorrectedNS = cur.RawNS + offsetNS
		base.OffsetNS = offsetNS
		base.Recoverable = true
		base.Evidence = fmt.Sprintf("delta_ticks=%d; added one 32-bit wrap (%d ns)", deltaTicks, wrapNS)
		return &base, offsetNS, false
	}

	// SSRC is the authoritative switch signal when both packets carry one: an
	// unchanged SSRC on a restarted clock is an illegal timestamp, not a new
	// source. Without SSRC data, a backward jump into a near-zero clock is the
	// only remaining switch evidence.
	haveSSRC := prev.Sample.RTPSSRC != 0 && cur.RTPSSRC != 0
	restartedClock := !haveSSRC && deltaTicks < 0 && cur.RawNS < stepNS
	if restartedClock {
		// Rebase so the segment begins one nominal step after the previous
		// sample, preserving a monotonic output timeline.
		want := prev.CorrectedNS + stepNS
		offsetNS = want - cur.RawNS
		base.Kind = KindSourceSwitch
		base.CorrectedNS = want
		base.OffsetNS = offsetNS
		base.Recoverable = true
		base.Evidence = fmt.Sprintf("delta_ticks=%d; restarted clock at %d ns; rebased to previous corrected end",
			deltaTicks, cur.RawNS)
		return &base, offsetNS, false
	}

	if deltaTicks < 0 {
		// Backward jump without wrap-scale distance, SSRC change, or a
		// near-zero restart: there is no evidence to choose a correction.
		base.Kind = KindInvalid
		base.Recoverable = false
		base.StopTrack = true
		base.Evidence = fmt.Sprintf("backward jump of %d ticks (%d ns) without wrap or source-switch evidence",
			deltaTicks, deltaNS)
		return &base, offsetNS, true
	}

	if deltaNS > maxForwardNS {
		base.Kind = KindInvalid
		base.Recoverable = false
		base.StopTrack = true
		base.Evidence = fmt.Sprintf("forward jump of %d ns exceeds %d ns with no wrap or source-switch evidence",
			deltaNS, int64(maxForwardNS))
		return &base, offsetNS, true
	}
	return nil, offsetNS, false
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
