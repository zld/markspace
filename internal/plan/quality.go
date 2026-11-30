package plan

import "math"

// The quality model is deliberately simple and documented so every chosen
// parameter is reviewable. It is the linear map
//
//	CRF    = round(51 - 39*quality), clamped to [12, 51]
//	quality = (51 - CRF) / 39
//
// which gives the reference points below:
//
//	quality 0.95 -> CRF 14
//	quality 0.90 -> CRF 16
//	quality 0.80 -> CRF 20
//	quality 0.50 -> CRF 32
//	quality 0.00 -> CRF 51
//
// The model is monotone decreasing in CRF, which lets the planner pick the
// highest (cheapest) CRF that still meets the floor.
const (
	crfMin = 12
	crfMax = 51
)

func crfForQuality(q float64) int {
	if q <= 0 {
		return crfMax
	}
	if q >= 1 {
		return crfMin
	}
	crf := int(math.Round(float64(crfMax) - float64(crfMax-crfMin)*q))
	return clampCRF(crf)
}

func qualityForCRF(crf int) float64 {
	q := float64(crfMax-crf) / float64(crfMax-crfMin)
	if q < 0 {
		return 0
	}
	if q > 1 {
		return 1
	}
	return q
}

func clampCRF(crf int) int {
	if crf < crfMin {
		return crfMin
	}
	if crf > crfMax {
		return crfMax
	}
	return crf
}

// estimateEncodeMs models processing time from pixel rate and CRF: a
// 1080p30 stream at CRF 23 takes roughly 12 ms per second of media on the
// reference machine, scaling with pixels and with CRF (higher CRF is
// cheaper). It is a budget check, not a benchmark.
func estimateEncodeMs(width, height uint32, fps float64, crf int) int64 {
	if width == 0 || height == 0 {
		return 1
	}
	if fps <= 0 {
		fps = 30
	}
	pixelsPerSecond := float64(width) * float64(height) * fps
	ms := pixelsPerSecond / 1_000_000 * 12 * float64(crf) / 23
	if ms < 1 {
		return 1
	}
	return int64(ms)
}

// minViableBitrate is the lowest bitrate that can carry the modelled
// quality floor. The bits-per-pixel-per-second coefficient is anchored at
// 0.040 for a 0.80 floor and grows by 0.233 per unit of quality, which
// places 1080p30 at floor 0.95 around 4.7 Mb/s. It is a feasibility guard,
// not a rate-control target.
func minViableBitrate(width, height uint32, fps float64, qualityFloor float64) int64 {
	if fps <= 0 {
		fps = 30
	}
	bpp := 0.040 + (qualityFloor-0.80)*0.233
	if bpp < 0.005 {
		bpp = 0.005
	}
	pixelsPerSecond := float64(width) * float64(height) * fps
	bits := int64(pixelsPerSecond * bpp)
	if bits < 1_000_000 {
		bits = 1_000_000
	}
	return bits
}
