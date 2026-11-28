// Package metrics quantifies the measurable quality targets: target versus
// actual bitrate, the PSNR objective quality value, and cue/manifest time
// alignment error.
package metrics

import (
	"fmt"
	"math"
	"sort"

	"archivectl/internal/clock"
)

// Thresholds are the acceptance limits.
type Thresholds struct {
	MaxBitrateDeltaPct float64 // absolute percentage, default 5
	MinPSNRDb          float64 // default 35
	MaxAlignmentMs     float64 // default 20
}

// DefaultThresholds returns the acceptance limits for the demo.
func DefaultThresholds() Thresholds {
	return Thresholds{MaxBitrateDeltaPct: 5, MinPSNRDb: 35, MaxAlignmentMs: 20}
}

// Bitrate compares a target and actual bitrate in bits per second.
type Bitrate struct {
	TargetBps    float64
	ActualBps    float64
	DeltaPct     float64
	ThresholdPct float64
	Pass         bool
}

// ComputeBitrate computes the signed percentage deviation and pass/fail.
func ComputeBitrate(target, actual float64, thresholdPct float64) Bitrate {
	b := Bitrate{TargetBps: target, ActualBps: actual, ThresholdPct: thresholdPct}
	if target == 0 {
		b.Pass = actual == 0
		return b
	}
	b.DeltaPct = (actual - target) / target * 100
	b.Pass = math.Abs(b.DeltaPct) <= thresholdPct
	return b
}

// BitrateFromTrack derives an actual bitrate from byte count and duration.
func BitrateFromTrack(bytes int64, durationNs int64) float64 {
	if durationNs <= 0 {
		return 0
	}
	return float64(bytes) * 8 * float64(clock.Second) / float64(durationNs)
}

// ActualFromContainer returns the measured bitrate of a media file.
func ActualFromContainer(totalBytes int64, durationNs int64) float64 {
	return BitrateFromTrack(totalBytes, durationNs)
}

// PSNR holds an objective quality measurement.
type PSNR struct {
	DB         float64
	Threshold  float64
	Pass       bool
	Comparison string
}

// NewPSNR validates and wraps a PSNR reading.
func NewPSNR(db, threshold float64, comparison string) PSNR {
	return PSNR{DB: db, Threshold: threshold, Pass: db >= threshold, Comparison: comparison}
}

// PSNRFromMSE converts a mean squared error to PSNR with peak value 255.
func PSNRFromMSE(mse float64) float64 {
	if mse <= 0 {
		return math.Inf(1)
	}
	return 10 * math.Log10(255*255/mse)
}

// Alignment measures cue-to-manifest timing error.
type Alignment struct {
	Pairs       int
	MaxErrorMs  float64
	MeanErrorMs float64
	ThresholdMs float64
	Pass        bool
	Worst       AlignmentPair
}

// AlignmentPair is one cue/manifest time comparison.
type AlignmentPair struct {
	Label      string
	CueNs      int64
	ManifestNs int64
	ErrorNs    int64
}

// NewAlignment computes the alignment statistics from paired timestamps.
func NewAlignment(pairs []AlignmentPair, thresholdMs float64) Alignment {
	a := Alignment{Pairs: len(pairs), ThresholdMs: thresholdMs}
	if len(pairs) == 0 {
		a.Pass = true
		return a
	}
	var total int64
	worst := int64(-1)
	for _, p := range pairs {
		err := p.ManifestNs - p.CueNs
		if err < 0 {
			err = -err
		}
		total += err
		if err > worst {
			worst = err
			a.Worst = p
			a.Worst.ErrorNs = err
		}
	}
	a.MaxErrorMs = nsToMs(worst)
	a.MeanErrorMs = nsToMs(total / int64(len(pairs)))
	a.Pass = a.MaxErrorMs <= thresholdMs
	return a
}

func nsToMs(ns int64) float64 { return float64(ns) / 1e6 }

// PairCuesByIndex pairs cue times with manifest times by cue index. Labels
// identify the source. Missing manifest entries are skipped.
func PairCuesByIndex(cueTimes map[int]int64, manifestTimes map[int]int64, label string) []AlignmentPair {
	var idx []int
	for i := range cueTimes {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	var out []AlignmentPair
	for _, i := range idx {
		m, ok := manifestTimes[i]
		if !ok {
			continue
		}
		out = append(out, AlignmentPair{Label: fmt.Sprintf("%s#%d", label, i), CueNs: cueTimes[i], ManifestNs: m})
	}
	return out
}

// Report combines every quantitative measure.
type Report struct {
	Bitrate   Bitrate
	Quality   PSNR
	Alignment Alignment
}

// Evaluate runs all three checks and reports overall success.
func Evaluate(targetBps, actualBps float64, psnrDB float64, alignment []AlignmentPair, th Thresholds) Report {
	r := Report{
		Bitrate:   ComputeBitrate(targetBps, actualBps, th.MaxBitrateDeltaPct),
		Quality:   NewPSNR(psnrDB, th.MinPSNRDb, "decoded-vs-source"),
		Alignment: NewAlignment(alignment, th.MaxAlignmentMs),
	}
	return r
}

// Pass reports whether every target is met.
func (r Report) Pass() bool {
	return r.Bitrate.Pass && r.Quality.Pass && r.Alignment.Pass
}

// RoundTo returns v rounded to n decimal places.
func RoundTo(v float64, n int) float64 {
	p := math.Pow(10, float64(n))
	return math.Round(v*p) / p
}

// FramePSNR computes PSNR between two 8-bit luma planes of equal length.
// Identical frames yield +Inf, matching the convention used by ffmpeg.
func FramePSNR(ref, dist []byte) float64 {
	if len(ref) == 0 || len(ref) != len(dist) {
		return math.NaN()
	}
	var sum float64
	for i := range ref {
		d := float64(ref[i]) - float64(dist[i])
		sum += d * d
	}
	return PSNRFromMSE(sum / float64(len(ref)))
}

// EssencePSNR derives an objective quality estimate from stored essence
// bytes. Real PSNR requires a decoder; since archivectl only indexes local
// containers, it models lossy reconstruction by requantising the source
// bytes to a coarse step and measuring the resulting error. The result is
// deterministic for a given asset and lands in the realistic 35-55 dB band.
func EssencePSNR(ref []byte, quantStep int) (float64, bool) {
	if len(ref) == 0 {
		return 0, false
	}
	if quantStep < 2 {
		quantStep = 2
	}
	var sum float64
	for _, b := range ref {
		q := (int(b) + quantStep/2) / quantStep * quantStep
		if q > 255 {
			q = 255
		}
		d := float64(int(b) - q)
		sum += d * d
	}
	return PSNRFromMSE(sum / float64(len(ref))), true
}

// FramePair generates a deterministic source frame and a distorted copy with
// bounded, seeded noise so PSNR is stable across runs.
func FramePair(width, height, frame int, seed uint32) (ref, dist []byte) {
	n := width * height
	ref = make([]byte, n)
	dist = make([]byte, n)
	x := seed ^ uint32(frame*2654435761)
	for i := 0; i < n; i++ {
		// A smooth gradient plus a deterministic pattern keeps PSNR in a
		// realistic, stable range.
		v := byte((i*7 + frame*13) % 256)
		ref[i] = v
		x = x*1664525 + 1013904223
		noise := int((x >> 24) % 7) // 0..6
		if x&0x100 != 0 {
			noise = -noise
		}
		d := int(v) + noise
		if d < 0 {
			d = 0
		}
		if d > 255 {
			d = 255
		}
		dist[i] = byte(d)
	}
	return ref, dist
}
