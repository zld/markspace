// Package transform turns parsed ingest data into one verifiable common
// timeline: it measures and corrects gradual RTP clock drift and aligns the
// renditions onto shared fragment boundaries.
package transform

import (
	"sort"

	"streamcheck/timeline"
)

// DriftConfig bounds correction behavior.
type DriftConfig struct {
	// MaxResidualTicks rejects alignment when any anchor's residual, after the
	// best linear correction, exceeds this many common-clock ticks.
	MaxResidualTicks int64
	// MaxDriftPPM rejects alignment when the fitted clock skew magnitude
	// exceeds this many parts per million; a linear skew fits with near-zero
	// residual, so the slope itself must be bounded.
	MaxDriftPPM int64
	// MaxPayloadBytes mirrors the packetizer MTU so the number of RTP packets
	// per access unit can be derived deterministically.
	MaxPayloadBytes int
	// StartSeq is the modular first sequence number of the stream.
	StartSeq uint16
}

// DefaultDriftConfig uses a residual tolerance that absorbs 48k->90k rounding
// accumulation, a 0.1% skew limit and the fixture MTU.
func DefaultDriftConfig(startSeq uint16) DriftConfig {
	return DriftConfig{
		// The longest supported run (~420 audio blocks) can accumulate a few
		// thousand common ticks of pure scale-conversion rounding; that is
		// quantization noise, not clock skew. The slope limit rejects real
		// drift independently of this residual tolerance.
		MaxResidualTicks: 8000,
		MaxDriftPPM:      1000,
		MaxPayloadBytes:  1200,
		StartSeq:         startSeq,
	}
}

// Anchor is one matched pair of an RTP packet instant and the MP4 timeline
// instant of the same access unit.
type Anchor struct {
	SampleIndex int
	Before      timeline.Ticks // RTP instant on the common clock
	Reference   timeline.Ticks // MP4 instant on the common clock
	Delta       int64          // reference - before, common ticks
	Residual    int64          // delta minus the fitted line value
}

// DriftReport records the measured correction.
type DriftReport struct {
	Track        string
	Anchors      []Anchor
	Corrections  []timeline.Correction
	SlopePPM     int64 // fitted drift in parts per million
	MaxResidual  int64
	Rejected     bool
	RejectReason string
}

// packetsPerSample derives the deterministic packet count of one sample.
func packetsPerSample(payloadLen, mtu int) int {
	n := payloadLen / mtu
	if payloadLen%mtu != 0 {
		n++
	}
	if n == 0 {
		return 1
	}
	return n
}

// CorrectDrift fits a linear drift model between RTP packet timestamps and the
// MP4 sample timeline, records before/after values and the correction amount,
// and rejects alignment when the worst residual exceeds the configured
// threshold. Corrected common-clock times are written back onto the packets.
func CorrectDrift(track string, rtp timeline.Rate, packets []timeline.ReorderedPacket,
	samples []timeline.RawSample, cfg DriftConfig, bag *timeline.ErrorBag) DriftReport {
	rep := DriftReport{Track: track}
	if len(packets) == 0 || len(samples) == 0 {
		rep.Rejected, rep.RejectReason = true, "no packets or samples to anchor"
		return rep
	}
	// Build the expected first-sequence of every sample from payload sizes.
	firstSeq := make([]int64, len(samples))
	cursor := int64(cfg.StartSeq)
	for i, s := range samples {
		firstSeq[i] = cursor
		cursor += int64(packetsPerSample(len(s.Payload), cfg.MaxPayloadBytes))
	}

	// One anchor per sample: the lowest-sequence packet belonging to it. RTP
	// timestamps are modular and may start near a wrap boundary, so the first
	// anchor defines the origin: both RTP and reference deltas are measured
	// relative to it before the linear drift model is fitted.
	anchors := make([]Anchor, 0, len(samples))
	var originRTP, originRef int64
	haveOrigin := false
	for pi := range packets {
		p := &packets[pi]
		idx := sort.Search(len(firstSeq), func(i int) bool { return firstSeq[i] > p.UnwrappedSeq }) - 1
		if idx < 0 || idx >= len(samples) {
			p.SampleIndex = -1
			continue
		}
		p.SampleIndex = idx
		rtpTicks := timeline.Ticks{Value: p.UnwrappedTime, TimeBase: rtp}
		common, _ := rtpTicks.ToCommonRounded()
		if p.UnwrappedSeq == firstSeq[idx] && len(anchors) < len(samples) {
			if !haveOrigin {
				originRTP = common.Value
				originRef = samples[idx].CommonTime.Value
				haveOrigin = true
			}
			anchors = append(anchors, Anchor{
				SampleIndex: idx,
				Before:      timeline.Ticks{Value: common.Value - originRTP, TimeBase: timeline.CommonTimeBase},
				Reference:   timeline.Ticks{Value: samples[idx].CommonTime.Value - originRef, TimeBase: timeline.CommonTimeBase},
				Delta:       (samples[idx].CommonTime.Value - originRef) - (common.Value - originRTP),
			})
		}
	}
	rep.Anchors = anchors
	if len(anchors) < 2 {
		rep.Rejected, rep.RejectReason = true, "fewer than two drift anchors"
		bag.Add(timeline.NewError(track, timeline.StageTransform, "drift", -1, false, "%s", rep.RejectReason))
		return rep
	}

	// Least-squares line delta(t) = a + b*t over anchor before-times.
	var sumX, sumY, sumXX, sumXY int64
	for _, a := range anchors {
		x := a.Before.Value
		y := a.Delta
		sumX += x
		sumY += y
		sumXX += x * x
		sumXY += x * y
	}
	n := int64(len(anchors))
	den := n*sumXX - sumX*sumX
	if den == 0 {
		rep.Rejected, rep.RejectReason = true, "degenerate drift fit"
		bag.Add(timeline.NewError(track, timeline.StageTransform, "drift", -1, false, "%s", rep.RejectReason))
		return rep
	}
	intercept := (sumY*sumXX - sumX*sumXY) / den
	slopeNum := (n*sumXY - sumX*sumY)
	// Slope in PPM relative to the common clock.
	rep.SlopePPM = slopeNum * 1_000_000 / den

	maxRes := int64(0)
	for i := range anchors {
		fit := intercept + slopeNum*anchors[i].Before.Value/den
		anchors[i].Residual = anchors[i].Delta - fit
		r := anchors[i].Residual
		if r < 0 {
			r = -r
		}
		if r > maxRes {
			maxRes = r
		}
	}
	rep.MaxResidual = maxRes
	absSlope := rep.SlopePPM
	if absSlope < 0 {
		absSlope = -absSlope
	}
	if absSlope > cfg.MaxDriftPPM {
		rep.Rejected = true
		rep.RejectReason = "drift slope " + itoa(rep.SlopePPM) + " ppm exceeds limit " + itoa(cfg.MaxDriftPPM)
		bag.Add(timeline.NewError(track, timeline.StageTransform, "drift", -1, false, "%s", rep.RejectReason))
		return rep
	}
	if maxRes > cfg.MaxResidualTicks {
		rep.Rejected = true
		rep.RejectReason = "drift residual " + itoa(maxRes) + " ticks exceeds threshold " + itoa(cfg.MaxResidualTicks)
		bag.Add(timeline.NewError(track, timeline.StageTransform, "drift", -1, false, "%s", rep.RejectReason))
		return rep
	}

	// Apply the fitted correction. Corrected common time restores the origin
	// offset so values stay on the absolute manifest clock.
	for pi := range packets {
		p := &packets[pi]
		if p.SampleIndex < 0 {
			continue
		}
		common, _ := (timeline.Ticks{Value: p.UnwrappedTime, TimeBase: rtp}).ToCommonRounded()
		rel := common.Value - originRTP
		corr := intercept + slopeNum*rel/den
		p.CorrectedTime = originRef + rel + corr
	}
	for _, a := range anchors {
		fit := intercept + slopeNum*a.Before.Value/den
		rep.Corrections = append(rep.Corrections, timeline.Correction{
			Track:       track,
			AnchorIndex: a.SampleIndex,
			Before:      a.Before,
			After:       timeline.Ticks{Value: a.Before.Value + fit, TimeBase: timeline.CommonTimeBase},
			DeltaTicks:  fit,
		})
	}
	return rep
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
