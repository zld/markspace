package fixture

import (
	"crypto/sha256"
	"encoding/hex"
	"math"

	"streamcheck/timeline"
)

// FrameHash hashes the ordered frame payloads of all renditions. The order is
// fixed (rendition id, then frame index) so identical sources always yield the
// same digest.
func FrameHash(sources ...*Source) string {
	h := sha256.New()
	for _, s := range sources {
		for _, f := range s.Frames {
			h.Write(f.Payload)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// SegmentHash hashes the bytes that become fragment payloads: every sample
// payload in rendition and segment order.
func SegmentHash(fragmentPayloads ...[]byte) string {
	h := sha256.New()
	for _, p := range fragmentPayloads {
		h.Write(p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// PixelMean computes the mean grayscale pixel value across every frame. The
// result is bounded to [0,255] by construction.
func PixelMean(sources ...*Source) float64 {
	var sum uint64
	var n uint64
	for _, s := range sources {
		for _, f := range s.Frames {
			for _, v := range f.Y {
				sum += uint64(v)
				n++
			}
		}
	}
	if n == 0 {
		return 0
	}
	mean := float64(sum) / float64(n)
	return math.Round(mean*10000) / 10000
}

// AudioPeakDBFS returns the peak absolute PCM amplitude in dBFS. It can never
// exceed 0 dBFS because the generated samples stay within full scale.
func AudioPeakDBFS(sources ...*Source) float64 {
	var peak int64
	for _, s := range sources {
		for _, b := range s.Audio {
			for _, v := range b.Samples {
				a := int64(v)
				if a < 0 {
					a = -a
				}
				if a > peak {
					peak = a
				}
			}
		}
	}
	if peak == 0 {
		return math.Inf(-1)
	}
	db := 20 * math.Log10(float64(peak)/32767.0)
	return math.Round(db*10000) / 10000
}

// ComputeStats assembles the deterministic stats block printed by the CLI.
func ComputeStats(sources []*Source, fragmentPayloads [][]byte) timeline.Stats {
	return timeline.Stats{
		FrameHash:     FrameHash(sources...),
		SegmentHash:   SegmentHash(fragmentPayloads...),
		PixelMean:     PixelMean(sources...),
		AudioPeakDBFS: AudioPeakDBFS(sources...),
	}
}
