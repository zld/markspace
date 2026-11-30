package audio

import (
	"math"

	"mediacore/internal/ebml"
)

// Loudness and peak contract.
const (
	TargetLUFS        = -18.0
	LoudnessTolerance = 0.5
	MaxTruePeakDBTP   = -1.0
	// Block/hop sizes for the kernel's fixed EBU-style gating, at 48 kHz.
	blockFrames = 19_200 // 400 ms
	hopFrames   = 4_800  // 100 ms
	winFrames   = 4_800  // anomaly window, 100 ms
	absGateLUFS = -70.0
	// clippingRail marks full-scale PCM-16 samples.
	clippingRail = 32767
	infFloorLUFS = -120.0
	nanosPerSec  = 1_000_000_000
)

// silenceFloor is the -70 dBFS amplitude threshold for silence windows.
var silenceFloor = math.Pow(10, -70.0/20.0)

// Interval is an anomalous time range with its handling conclusion.
type Interval struct {
	Kind       string // "silence" | "clipping"
	StartNanos int64
	EndNanos   int64
	Conclusion string
}

// Measurement holds loudness, true peak and anomaly findings.
type Measurement struct {
	IntegratedLUFS float64
	TruePeakDBTP   float64
	Silence        []Interval
	Clipping       []Interval
}

// NormalizeResult pairs the rendered PCM with the applied gains.
type NormalizeResult struct {
	PCM         []int16
	LinearGain  float64
	LimiterGain float64
	Before      Measurement
	After       Measurement
}

func safeLUFS(ms float64) float64 {
	if ms <= 0 {
		return infFloorLUFS
	}
	v := -0.691 + 10*math.Log10(ms)
	if math.IsInf(v, -1) || v < infFloorLUFS {
		return infFloorLUFS
	}
	return v
}

// Measure computes integrated loudness (fixed 400 ms/100 ms gating), 4x
// oversampled true peak, and silence/clipping intervals for stereo 48 kHz PCM.
func Measure(pcm []int16) Measurement {
	fl := PCM16ToFloat(pcm)
	frames := len(fl) / OutChannels
	if frames == 0 {
		return Measurement{IntegratedLUFS: infFloorLUFS, TruePeakDBTP: infFloorLUFS}
	}
	// Block mean-square values with 75% overlap, gated per EBU R128 shape.
	var blockMS []float64
	for start := 0; start+blockFrames <= frames; start += hopFrames {
		var sum float64
		n := 0
		for f := start; f < start+blockFrames; f++ {
			l := fl[f*OutChannels]
			r := fl[f*OutChannels+1]
			sum += l*l + r*r
			n += 2
		}
		blockMS = append(blockMS, sum/float64(n))
	}
	if len(blockMS) == 0 {
		// Stream shorter than one block: measure the whole tail.
		var sum float64
		for _, v := range fl {
			sum += v * v
		}
		blockMS = []float64{sum / float64(len(fl))}
	}
	var absGated []float64
	for _, ms := range blockMS {
		if safeLUFS(ms) > absGateLUFS {
			absGated = append(absGated, ms)
		}
	}
	gated := absGated
	if len(absGated) > 0 {
		mean := 0.0
		for _, ms := range absGated {
			mean += ms
		}
		mean /= float64(len(absGated))
		relGate := safeLUFS(mean) - 10
		gated = gated[:0]
		for _, ms := range absGated {
			if safeLUFS(ms) > relGate {
				gated = append(gated, ms)
			}
		}
	}
	integratedMS := 0.0
	for _, ms := range gated {
		integratedMS += ms
	}
	if len(gated) == 0 {
		integratedMS = blockMS[0]
	} else {
		integratedMS /= float64(len(gated))
	}
	m := Measurement{
		IntegratedLUFS: safeLUFS(integratedMS),
		TruePeakDBTP:   truePeak(fl),
		Silence:        scanIntervals(fl, frames, "silence"),
		Clipping:       scanIntervals(fl, frames, "clipping"),
	}
	return m
}

// truePeak oversamples each channel 4x with linear interpolation and returns
// the maximum level in dBTP.
func truePeak(fl []float64) float64 {
	peak := 0.0
	for ch := 0; ch < OutChannels; ch++ {
		prev := 0.0
		for f := 0; ; f++ {
			var cur float64
			has := f*OutChannels+ch < len(fl)
			if has {
				cur = fl[f*OutChannels+ch]
			}
			if f > 0 {
				for k := 0; k < 4; k++ {
					v := prev + (cur-prev)*float64(k)/4.0
					if a := math.Abs(v); a > peak {
						peak = a
					}
				}
			}
			if !has {
				break
			}
			prev = cur
		}
	}
	if peak <= 0 {
		return infFloorLUFS
	}
	return 20 * math.Log10(peak)
}

// scanIntervals merges contiguous 100 ms anomaly windows into time ranges.
func scanIntervals(fl []float64, frames int, kind string) []Interval {
	type win struct{ start, end int }
	var wins []win
	for start := 0; start < frames; start += winFrames {
		end := start + winFrames
		if end > frames {
			end = frames
		}
		hit := false
		for f := start; f < end; f++ {
			l := fl[f*OutChannels]
			r := fl[f*OutChannels+1]
			switch kind {
			case "silence":
				if math.Abs(l) >= silenceFloor || math.Abs(r) >= silenceFloor {
					hit = true
				}
			case "clipping":
				if int(math.Abs(l)*32768) >= clippingRail ||
					int(math.Abs(r)*32768) >= clippingRail {
					hit = true
				}
			}
			if hit {
				break
			}
		}
		// hit means "contains signal/clip"; invert for silence.
		if (kind == "silence" && !hit) || (kind == "clipping" && hit) {
			wins = append(wins, win{start, end})
		}
	}
	var out []Interval
	for _, w := range wins {
		s := frameNanos(w.start)
		e := frameNanos(w.end)
		if n := len(out); n > 0 && out[n-1].EndNanos == s {
			out[n-1].EndNanos = e
			continue
		}
		conclusion := "isolated; preserved and flagged"
		if kind == "clipping" {
			conclusion = "gain-limited to -1 dBTP; flagged"
		}
		out = append(out, Interval{Kind: kind, StartNanos: s, EndNanos: e, Conclusion: conclusion})
	}
	return out
}

func frameNanos(frame int) int64 {
	return int64(math.Round(float64(frame) / float64(OutRate) * nanosPerSec))
}

// Normalize applies loudness gain toward -18 LUFS, then a true-peak limiter
// at -1 dBTP. Gains are derived from deterministic measurements.
func Normalize(pcm []int16) NormalizeResult {
	before := Measure(pcm)
	gain := math.Pow(10, (TargetLUFS-before.IntegratedLUFS)/20.0)
	scaled := make([]float64, len(pcm))
	for i, v := range pcm {
		scaled[i] = float64(v) / 32768.0 * gain
	}
	peak := 0.0
	for _, v := range scaled {
		if a := math.Abs(v); a > peak {
			peak = a
		}
	}
	limiter := 1.0
	peakDB := infFloorLUFS
	if peak > 0 {
		peakDB = 20 * math.Log10(peak)
		if peakDB > MaxTruePeakDBTP {
			limiter = math.Pow(10, (MaxTruePeakDBTP-peakDB)/20.0)
		}
	}
	for i := range scaled {
		scaled[i] *= limiter
	}
	out := FloatToPCM16(scaled)
	return NormalizeResult{
		PCM: out, LinearGain: gain, LimiterGain: limiter,
		Before: before, After: Measure(out),
	}
}

// Verdict is the pass/fail outcome against the receiver contract.
type Verdict struct {
	Pass            bool
	LoudnessErrorLU float64
	PeakOK          bool
	Reasons         []string
}

// Evaluate checks -18 LUFS +/-0.5 LU and true peak <= -1 dBTP.
func Evaluate(m Measurement) Verdict {
	v := Verdict{PeakOK: m.TruePeakDBTP <= MaxTruePeakDBTP}
	v.LoudnessErrorLU = math.Abs(m.IntegratedLUFS - TargetLUFS)
	if v.LoudnessErrorLU > LoudnessTolerance {
		v.Pass = false
		v.Reasons = append(v.Reasons, ebml.CodeThresholdMiss)
	}
	if !v.PeakOK {
		v.Reasons = append(v.Reasons, "true-peak-exceeded")
	}
	v.Pass = len(v.Reasons) == 0
	return v
}
