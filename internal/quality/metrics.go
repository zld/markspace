// Package quality computes the acceptance metrics on the same nanosecond
// time base and structured error model as the rest of the pipeline:
// target/actual bitrate per media window, PSNR between generated reference
// and processed frames, and playlist-to-sample alignment error.
package quality

import (
	"fmt"
	"math"

	"mediad/internal/clock"
	"mediad/internal/errorsx"
	"mediad/internal/media"
)

// BitrateReport describes one media time window.
type BitrateReport struct {
	WindowNanos   int64
	TargetBps     int
	ActualBps     int
	DeviationPct  float64
}

// Bitrate computes actual bitrate from the validated segment payload bytes
// over the total media duration and its signed deviation from target.
func Bitrate(payloadBytes int64, windowNanos int64, targetBps int) (BitrateReport, error) {
	if windowNanos <= 0 {
		return BitrateReport{}, errorsx.New(errorsx.CatInvalidDuration, "", -1,
			"bitrate window must be positive")
	}
	if targetBps <= 0 {
		return BitrateReport{}, errorsx.New(errorsx.CatMalformed, "", -1,
			"target bitrate must be positive")
	}
	seconds := float64(windowNanos) / float64(clock.NanosPerSecond)
	actual := int(math.Round(float64(payloadBytes*8) / seconds))
	dev := (float64(actual-targetBps) / float64(targetBps)) * 100
	return BitrateReport{
		WindowNanos:  windowNanos,
		TargetBps:    targetBps,
		ActualBps:    actual,
		DeviationPct: math.Round(dev*1000) / 1000,
	}, nil
}

// Frame is an 8-bit grayscale frame of Width*Height samples.
type Frame struct {
	Width  int
	Height int
	Y      []uint8
}

// PSNR computes peak signal-to-noise ratio in dB between two identically
// sized frames. Identical frames return +Inf, surfaced as MaxPSNRdB by
// callers that need a finite value.
func PSNR(ref, got Frame) (float64, error) {
	if ref.Width != got.Width || ref.Height != got.Height {
		return 0, errorsx.New(errorsx.CatMalformed, "", -1,
			fmt.Sprintf("frame size mismatch %dx%d vs %dx%d",
				ref.Width, ref.Height, got.Width, got.Height))
	}
	if len(ref.Y) != ref.Width*ref.Height || len(got.Y) != got.Width*got.Height {
		return 0, errorsx.New(errorsx.CatMalformed, "", -1, "frame buffer length mismatch")
	}
	var mse float64
	for i := range ref.Y {
		d := float64(ref.Y[i]) - float64(got.Y[i])
		mse += d * d
	}
	mse /= float64(len(ref.Y))
	if mse == 0 {
		return math.Inf(1), nil
	}
	return 10 * math.Log10((255*255)/mse), nil
}

// MaxPSNRdB is the finite cap reported for lossless frames (60 dB is well
// above the 35 dB acceptance floor).
const MaxPSNRdB = 60.0

// FinitePSNR maps +Inf (perfect match) to MaxPSNRdB and rounds otherwise.
func FinitePSNR(v float64) float64 {
	if math.IsInf(v, 1) {
		return MaxPSNRdB
	}
	return math.Round(v*100) / 100
}

// AlignmentSample pairs a playlist-declared segment boundary with the
// corresponding fMP4 sample time, both in nanoseconds.
type AlignmentSample struct {
	SegmentIndex    int
	PlaylistStartNs int64
	SampleStartNs   int64
}

// AlignmentError returns the per-boundary absolute error in milliseconds
// plus the maximum across all boundaries.
type AlignmentError struct {
	PerBoundaryMs []float64
	MaxMs         float64
}

// Alignment compares playlist segment start times against fMP4 sample
// base times. Both inputs already live on the shared nanosecond base, so
// the comparison introduces no timescale ambiguity.
func Alignment(samples []AlignmentSample) (AlignmentError, error) {
	out := AlignmentError{}
	for _, sm := range samples {
		diffNs := sm.PlaylistStartNs - sm.SampleStartNs
		ms := clock.NanosToMillisFloat(clock.Abs(diffNs))
		out.PerBoundaryMs = append(out.PerBoundaryMs, ms)
		if ms > out.MaxMs {
			out.MaxMs = ms
		}
	}
	if len(samples) == 0 {
		return out, errorsx.New(errorsx.CatMalformed, "", -1, "no alignment samples")
	}
	return out, nil
}

// Report aggregates every acceptance metric for terminal output.
type Report struct {
	TargetBps    int
	ActualBps    int
	DeviationPct float64
	PSNRdB       float64
	AlignmentMs  float64
}

// BuildReport assembles a Report from segment scans and frame pairs.
func BuildReport(targetBps int, payloadBytes, windowNanos int64,
	framePairs [][2]Frame, align []AlignmentSample) (Report, error) {
	br, err := Bitrate(payloadBytes, windowNanos, targetBps)
	if err != nil {
		return Report{}, err
	}
	var psnrSum float64
	for _, pair := range framePairs {
		v, err := PSNR(pair[0], pair[1])
		if err != nil {
			return Report{}, err
		}
		psnrSum += FinitePSNR(v)
	}
	psnrAvg := MaxPSNRdB
	if len(framePairs) > 0 {
		psnrAvg = math.Round((psnrSum/float64(len(framePairs)))*100) / 100
	}
	al, err := Alignment(align)
	if err != nil {
		return Report{}, err
	}
	return Report{
		TargetBps:    br.TargetBps,
		ActualBps:    br.ActualBps,
		DeviationPct: br.DeviationPct,
		PSNRdB:       psnrAvg,
		AlignmentMs:  math.Round(al.MaxMs*1000) / 1000,
	}, nil
}

// SegmentPayloadBytes sums mdat payload bytes across validated scans.
func SegmentPayloadBytes(reports []*media.SegmentReport) int64 {
	var n int64
	for _, r := range reports {
		n += r.PayloadBytes
	}
	return n
}

// WindowNanos sums validated segment durations.
func WindowNanos(reports []*media.SegmentReport) int64 {
	var n int64
	for _, r := range reports {
		n += r.TotalDuration
	}
	return n
}
