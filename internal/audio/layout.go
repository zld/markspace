// Package audio performs deterministic PCM conversion: resampling to
// 48 kHz, channel layout normalization to stereo, loudness normalization to
// -18 LUFS and true-peak limiting. All processing uses integer PCM-16 input
// and output with explicit, reproducible rounding.
package audio

import "math"

// Layout names accepted on the command line and in reports.
const (
	LayoutMono   = "mono"
	LayoutStereo = "stereo"
	LayoutMulti  = "multi"
)

// Standard output parameters.
const (
	OutRate     = 48000
	OutChannels = 2
)

// downmixGain is applied to every mixed branch so multi-channel material
// cannot sum into clipping. 1/sqrt(2) is the fixed deterministic coefficient.
var downmixGain = math.Sqrt(0.5)

// LayoutName maps a channel count to its kernel layout label.
func LayoutName(channels int) string {
	switch {
	case channels <= 1:
		return LayoutMono
	case channels == 2:
		return LayoutStereo
	default:
		return LayoutMulti
	}
}

// Deinterleave splits interleaved PCM-16 samples into per-channel slices.
func Deinterleave(pcm []int16, channels int) [][]int16 {
	if channels <= 0 {
		return nil
	}
	frames := len(pcm) / channels
	out := make([][]int16, channels)
	for c := range out {
		out[c] = make([]int16, frames)
	}
	for f := 0; f < frames; f++ {
		for c := 0; c < channels; c++ {
			out[c][f] = pcm[f*channels+c]
		}
	}
	return out
}

// Interleave joins per-channel slices back into interleaved PCM-16.
func Interleave(chans [][]int16) []int16 {
	if len(chans) == 0 {
		return nil
	}
	frames := len(chans[0])
	out := make([]int16, frames*len(chans))
	for f := 0; f < frames; f++ {
		for c := range chans {
			if f < len(chans[c]) {
				out[f*len(chans)+c] = chans[c][f]
			}
		}
	}
	return out
}

// ToStereo maps arbitrary channel counts onto a deterministic stereo pair.
//
//	mono   -> duplicated to L/R
//	stereo -> passthrough
//	multi  -> even-indexed channels sum to L, odd-indexed to R, each branch
//	          scaled by 1/sqrt(2) per extra channel pair so sums stay bounded.
func ToStereo(chans [][]int16) [][]int16 {
	if len(chans) == 0 {
		return [][]int16{{}, {}}
	}
	frames := len(chans[0])
	if len(chans) == 1 {
		mono := chans[0]
		l := append([]int16(nil), mono...)
		r := append([]int16(nil), mono...)
		return [][]int16{l, r}
	}
	if len(chans) == 2 {
		return [][]int16{
			append([]int16(nil), chans[0]...),
			append([]int16(nil), chans[1]...),
		}
	}
	l := make([]int16, frames)
	r := make([]int16, frames)
	pairs := (len(chans) + 1) / 2
	g := math.Pow(downmixGain, float64(pairs))
	for f := 0; f < frames; f++ {
		var sl, sr float64
		for c := range chans {
			v := float64(chans[c][f]) * g
			if c%2 == 0 {
				sl += v
			} else {
				sr += v
			}
		}
		l[f] = clamp16(math.Round(sl))
		r[f] = clamp16(math.Round(sr))
	}
	return [][]int16{l, r}
}

// Mix sums several stereo streams (already 48 kHz) sample-by-sample with
// hard clamping. Streams shorter than the longest contribute silence.
func Mix(streams ...[]int16) []int16 {
	maxFrames := 0
	for _, s := range streams {
		if n := len(s) / OutChannels; n > maxFrames {
			maxFrames = n
		}
	}
	out := make([]int16, maxFrames*OutChannels)
	acc := make([]float64, maxFrames*OutChannels)
	for _, s := range streams {
		for i, v := range s {
			acc[i] += float64(v)
		}
	}
	for i, v := range acc {
		out[i] = clamp16(math.Round(v))
	}
	return out
}

// clamp16 constrains a float sample to the PCM-16 range.
func clamp16(v float64) int16 {
	if v > math.MaxInt16 {
		return math.MaxInt16
	}
	if v < math.MinInt16 {
		return math.MinInt16
	}
	return int16(v)
}

// PCM16ToFloat converts PCM-16 to full-scale float64 in [-1, 1].
func PCM16ToFloat(s []int16) []float64 {
	out := make([]float64, len(s))
	for i, v := range s {
		out[i] = float64(v) / 32768.0
	}
	return out
}

// FloatToPCM16 converts full-scale floats back to PCM-16 with rounding.
func FloatToPCM16(f []float64) []int16 {
	out := make([]int16, len(f))
	for i, v := range f {
		out[i] = clamp16(math.Round(v * 32768.0))
	}
	return out
}
