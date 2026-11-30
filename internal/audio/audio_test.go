package audio

import (
	"math"
	"testing"
)

func sineStereo(frames int, amp float64, freq float64) []int16 {
	out := make([]int16, frames*2)
	for f := 0; f < frames; f++ {
		v := int16(math.Round(amp * math.Sin(2*math.Pi*freq*float64(f)/OutRate)))
		out[f*2] = v
		out[f*2+1] = v
	}
	return out
}

// targetAmplitude is the PCM-16 sine amplitude whose integrated loudness is
// approximately -18 LUFS (sine RMS: -3.01 dB relative to its peak).
func targetAmplitude() int16 {
	rms := math.Pow(10, TargetLUFS/20.0)
	return int16(math.Round(rms * math.Sqrt2 * 32768))
}

func TestMonoExpansionAndStereoPassthrough(t *testing.T) {
	mono := []int16{10, -10, 20}
	got := ToStereo([][]int16{mono})
	if len(got) != 2 || len(got[0]) != 3 || got[1][1] != -10 {
		t.Fatalf("mono expansion wrong: %+v", got)
	}
	stereo := [][]int16{{1, 2}, {3, 4}}
	passthrough := ToStereo(stereo)
	if passthrough[0][1] != 2 || passthrough[1][0] != 3 {
		t.Fatalf("stereo passthrough mutated: %+v", passthrough)
	}
	// Input slices must not be modified.
	if stereo[0][0] != 1 {
		t.Fatal("ToStereo mutated its input")
	}
}

func TestMultichannelDownmixBounded(t *testing.T) {
	frames := 100
	chans := make([][]int16, 6)
	for c := range chans {
		chans[c] = make([]int16, frames)
		for f := range chans[c] {
			chans[c][f] = 20000
		}
	}
	got := ToStereo(chans)
	if len(got) != 2 || len(got[0]) != frames {
		t.Fatalf("downmix shape: %d x %d", len(got), len(got[0]))
	}
	for f := 0; f < frames; f++ {
		if math.Abs(float64(got[0][f])) > math.MaxInt16 ||
			math.Abs(float64(got[1][f])) > math.MaxInt16 {
			t.Fatalf("downmix out of PCM-16 range at %d", f)
		}
	}
}

func TestResampleDoublingAndDeterminism(t *testing.T) {
	in := make([]int16, 2400) // 100 ms at 24 kHz
	for i := range in {
		in[i] = int16(i)
	}
	a := ResampleLinear(in, 24000, 48000)
	b := ResampleLinear(in, 24000, 48000)
	if len(a) != 4800 {
		t.Fatalf("output frames=%d want 4800", len(a))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("resample non-deterministic at %d", i)
		}
	}
	// Even output samples land exactly on input samples.
	if a[0] != 0 || a[2] != 1 {
		t.Fatalf("endpoint interpolation wrong: %d %d", a[0], a[2])
	}
	// Same rate is a copy, never shared storage.
	same := ResampleLinear(in, 48000, 48000)
	same[0] = -1
	if in[0] == -1 {
		t.Fatal("same-rate resample must copy, not alias")
	}
}

func TestConvertFrameAccounting(t *testing.T) {
	pcm := make([]int16, 2400) // mono, 24 kHz, 100 ms
	for i := range pcm {
		pcm[i] = 3000
	}
	res, merr := Convert([]TrackInput{{Number: 1, Rate: 24000, Channels: 1, PCM: pcm}})
	if merr != nil {
		t.Fatalf("convert: %v", merr)
	}
	if res.Rate != 48000 || res.Channels != 2 {
		t.Fatalf("output params: %d Hz %d ch", res.Rate, res.Channels)
	}
	if res.InputFrames != 2400 || res.OutputFrames != 4800 {
		t.Fatalf("frames in=%d out=%d", res.InputFrames, res.OutputFrames)
	}
	if len(res.PCM) != 4800*2 {
		t.Fatalf("pcm length=%d", len(res.PCM))
	}
}

func TestConvertRejectsInvalidTrack(t *testing.T) {
	if _, merr := Convert(nil); merr == nil || merr.Code != "MC-INV-001" {
		t.Fatalf("empty input: %v", merr)
	}
	if _, merr := Convert([]TrackInput{{Rate: 0, Channels: 2}}); merr == nil {
		t.Fatal("expected failure for zero rate")
	}
}

func TestLoudnessNormalizationHitsTarget(t *testing.T) {
	pcm := sineStereo(48000, float64(targetAmplitude())/2.0, 440)
	nr := Normalize(pcm)
	v := Evaluate(nr.After)
	if !v.Pass {
		t.Fatalf("normalized output fails: lufs=%.2f peak=%.2f reasons=%v",
			nr.After.IntegratedLUFS, nr.After.TruePeakDBTP, v.Reasons)
	}
	if math.Abs(nr.After.IntegratedLUFS-TargetLUFS) > LoudnessTolerance {
		t.Fatalf("loudness %.2f outside ±%.1f of %.1f",
			nr.After.IntegratedLUFS, LoudnessTolerance, TargetLUFS)
	}
	if nr.After.TruePeakDBTP > MaxTruePeakDBTP {
		t.Fatalf("true peak %.2f > %.1f dBTP", nr.After.TruePeakDBTP, MaxTruePeakDBTP)
	}
}

func TestLoudnessDeterministic(t *testing.T) {
	pcm := sineStereo(48000, 2000, 300)
	a := Normalize(pcm)
	b := Normalize(pcm)
	if len(a.PCM) != len(b.PCM) {
		t.Fatal("length mismatch")
	}
	for i := range a.PCM {
		if a.PCM[i] != b.PCM[i] {
			t.Fatalf("normalization non-deterministic at %d", i)
		}
	}
}

func TestSilenceIntervalFlagged(t *testing.T) {
	pcm := make([]int16, 48000*2) // 1 s digital silence
	m := Measure(pcm)
	if len(m.Silence) == 0 {
		t.Fatal("silence must produce an anomaly interval")
	}
	full := m.Silence[0]
	if full.StartNanos != 0 || full.EndNanos <= 0 {
		t.Fatalf("silence interval bounds wrong: %+v", full)
	}
	if full.Conclusion == "" {
		t.Fatal("interval must carry a handling conclusion")
	}
}

func TestClippingIntervalAndLimiter(t *testing.T) {
	// Material that reaches the PCM-16 full-scale rail.
	pcm := sineStereo(48000, math.MaxInt16, 440)
	m := Measure(pcm)
	if len(m.Clipping) == 0 {
		t.Fatal("full-scale sine must be flagged as clipping")
	}
	nr := Normalize(pcm)
	if nr.After.TruePeakDBTP > MaxTruePeakDBTP+0.05 {
		t.Fatalf("limiter failed: peak=%.2f dBTP", nr.After.TruePeakDBTP)
	}
	for _, v := range nr.PCM {
		if int(math.Abs(float64(v))) >= clippingRail {
			t.Fatal("limited output still hits the clipping rail")
		}
	}
}

func TestEvaluateThresholds(t *testing.T) {
	good := Measure(Normalize(sineStereo(48000, float64(targetAmplitude()), 440)).PCM)
	if !Evaluate(good).Pass {
		t.Fatal("on-target material must pass")
	}
	loud := Measure(sineStereo(48000, math.MaxInt16, 440))
	if Evaluate(loud).Pass {
		t.Fatal("over-loud material must fail")
	}
}

func TestInterleaveRoundTrip(t *testing.T) {
	pcm := []int16{1, 2, 3, 4, 5, 6}
	chans := Deinterleave(pcm, 3)
	back := Interleave(chans)
	if len(back) != len(pcm) {
		t.Fatalf("length %d", len(back))
	}
	for i := range pcm {
		if back[i] != pcm[i] {
			t.Fatalf("at %d got %d want %d", i, back[i], pcm[i])
		}
	}
}
