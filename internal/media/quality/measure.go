// Package quality turns archive constraints into concrete, auditable
// transformation configs and measures objective quality on the synthetic
// sample payloads carried by local fMP4 segments. No metric is invented:
// PSNR is computed from an actual mean-squared-error over byte samples, and
// any metric that cannot be computed is reported as unavailable.
package quality

import (
	"bytes"
	"errors"
	"math"
	"os"

	"github.com/abema/go-mp4"
)

// MaxReportablePSNR is the documented ceiling for a lossless comparison.
// JSON cannot represent +Inf, so a zero-MSE comparison is reported at this
// value together with Lossless=true instead of fabricating a larger number.
const MaxReportablePSNR = 60.0

// ErrNoSamples means an MP4/fMP4 file exposed no mdat payload to measure.
var ErrNoSamples = errors.New("no mdat samples available for measurement")

// ReadMDATSamples parses an MP4/fMP4 file with go-mp4 and concatenates
// every mdat payload. Box structure is validated while reading, so a
// truncated file fails here rather than producing short samples silently.
func ReadMDATSamples(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var samples []byte
	handler := func(h *mp4.ReadHandle) (interface{}, error) {
		if h.BoxInfo.Type.String() == "mdat" {
			var buf bytes.Buffer
			if _, err := h.ReadData(&buf); err != nil {
				return nil, err
			}
			if uint64(buf.Len()) != h.BoxInfo.Size-h.BoxInfo.HeaderSize {
				return nil, errors.New("truncated mdat payload")
			}
			samples = append(samples, buf.Bytes()...)
			return nil, nil
		}
		return h.Expand()
	}
	if _, err := mp4.ReadBoxStructure(f, handler); err != nil {
		return nil, err
	}
	if len(samples) == 0 {
		return nil, ErrNoSamples
	}
	return samples, nil
}

// QuantizeStep picks a uniform quantizer step size for the available bit
// budget. step is always at least 2 (the transform is lossy) and bounded by
// 128. Tighter budgets produce coarser steps and therefore lower PSNR.
func QuantizeStep(bitrateBps int64, durationNanos int64, sampleCount int) int {
	if bitrateBps <= 0 || durationNanos <= 0 || sampleCount <= 0 {
		return 128
	}
	// Bits per sample the budget allows.
	bitsPerSample := float64(bitrateBps) * (float64(durationNanos) / 1e9) / float64(sampleCount)
	// Eight bits per sample is the lossless reference for byte samples.
	step := int(math.Round(2.0 * 8.0 / math.Max(bitsPerSample, 0.01)))
	if step < 2 {
		return 2
	}
	if step > 128 {
		return 128
	}
	return step
}

// Quantize applies a mid-tread uniform quantizer with the given step.
func Quantize(src []byte, step int) []byte {
	if step < 2 {
		step = 2
	}
	out := make([]byte, len(src))
	for i, v := range src {
		out[i] = byte((int(v) / step) * step)
	}
	return out
}

// PSNR computes the peak signal-to-noise ratio in dB over equally long
// byte sample planes. It returns MaxReportablePSNR and lossless=true when
// the planes are identical.
func PSNR(reference, decoded []byte) (value float64, lossless bool, err error) {
	if len(reference) == 0 {
		return 0, false, ErrNoSamples
	}
	if len(reference) != len(decoded) {
		return 0, false, errors.New("sample plane length mismatch")
	}
	var sumSq float64
	for i, v := range reference {
		d := float64(v) - float64(decoded[i])
		sumSq += d * d
	}
	if sumSq == 0 {
		return MaxReportablePSNR, true, nil
	}
	mse := sumSq / float64(len(reference))
	return 10.0 * math.Log10((255.0*255.0)/mse), false, nil
}

// Measure runs the full pipeline on one segment file: parse samples,
// quantize at the selected bitrate, then compute PSNR.
func Measure(path string, bitrateBps int64, durationNanos int64) (psnr float64, lossless bool, samples int, err error) {
	ref, err := ReadMDATSamples(path)
	if err != nil {
		return 0, false, 0, err
	}
	step := QuantizeStep(bitrateBps, durationNanos, len(ref))
	decoded := Quantize(ref, step)
	psnr, lossless, err = PSNR(ref, decoded)
	return psnr, lossless, len(ref), err
}
