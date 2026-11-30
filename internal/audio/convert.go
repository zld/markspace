package audio

import "mediacore/internal/ebml"

// TrackInput is one decoded audio track ready for conversion.
type TrackInput struct {
	Number   uint64
	Rate     int
	Channels int
	// PCM interleaved s16le samples.
	PCM []int16
}

// FrameStats counts frames on both sides of the transform.
type FrameStats struct {
	InputFrames  int64
	OutputFrames int64
}

// Result is the deterministic output of one conversion run.
type Result struct {
	Rate         int
	Channels     int
	PCM          []int16 // interleaved stereo 48 kHz
	PerTrack     []TrackOutput
	InputFrames  int64
	OutputFrames int64
}

// TrackOutput records per-track accounting.
type TrackOutput struct {
	Number        uint64
	InputRate     int
	InputChannels int
	InputFrames   int64
	OutputFrames  int64
}

// Convert normalizes every track to 48 kHz stereo and mixes them.
func Convert(tracks []TrackInput) (Result, *ebml.MediaError) {
	if len(tracks) == 0 {
		return Result{}, ebml.NewError(ebml.CodeInvariant, "transform", -1, nil,
			false, "no audio tracks to convert")
	}
	res := Result{Rate: OutRate, Channels: OutChannels}
	var streams [][]int16
	for _, tr := range tracks {
		if tr.Rate <= 0 || tr.Channels <= 0 {
			return Result{}, ebml.NewError(ebml.CodeInvariant, "transform", -1, nil,
				false, "track %d has invalid rate/channels", tr.Number)
		}
		inFrames := len(tr.PCM) / tr.Channels
		res.InputFrames += int64(inFrames)
		chans := Deinterleave(tr.PCM, tr.Channels)
		for c := range chans {
			chans[c] = ResampleLinear(chans[c], tr.Rate, OutRate)
		}
		stereo := ToStereo(chans)
		outFrames := len(stereo[0])
		res.PerTrack = append(res.PerTrack, TrackOutput{
			Number: tr.Number, InputRate: tr.Rate, InputChannels: tr.Channels,
			InputFrames: int64(inFrames), OutputFrames: int64(outFrames),
		})
		streams = append(streams, Interleave(stereo))
	}
	res.PCM = Mix(streams...)
	res.OutputFrames = int64(len(res.PCM) / OutChannels)
	return res, nil
}

// ResampleLinear resamples one channel from inRate to outRate using
// deterministic linear interpolation with fixed half-up rounding. The same
// input always yields the same output, including at the endpoints.
func ResampleLinear(in []int16, inRate, outRate int) []int16 {
	if inRate == outRate || len(in) <= 1 {
		if inRate == outRate {
			return append([]int16(nil), in...)
		}
		// A single sample cannot be interpolated: hold it across the new rate.
		outN := scaleLength(len(in), inRate, outRate)
		out := make([]int16, outN)
		if len(in) == 1 {
			for i := range out {
				out[i] = in[0]
			}
		}
		return out
	}
	outN := scaleLength(len(in), inRate, outRate)
	out := make([]int16, outN)
	ratio := float64(inRate) / float64(outRate)
	for i := 0; i < outN; i++ {
		pos := float64(i) * ratio
		idx := int(pos)
		frac := pos - float64(idx)
		if idx >= len(in)-1 {
			out[i] = in[len(in)-1] // hold the final sample
			continue
		}
		v := float64(in[idx])*(1-frac) + float64(in[idx+1])*frac
		out[i] = clamp16(roundHalfUp(v))
	}
	return out
}

// scaleLength maps an input frame count to the output rate's count.
func scaleLength(inFrames, inRate, outRate int) int {
	if inFrames == 0 {
		return 0
	}
	n := int64(inFrames) * int64(outRate)
	q := n / int64(inRate)
	if n%int64(inRate) != 0 {
		q++ // round up so the tail interval is represented
	}
	return int(q)
}

// roundHalfUp rounds away from zero on ties, keeping output deterministic.
func roundHalfUp(v float64) float64 {
	if v >= 0 {
		return float64(int64(v + 0.5))
	}
	return float64(-int64(-v + 0.5))
}
