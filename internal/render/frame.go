// Package render produces offscreen frame statistics from a synthetic video
// sequence. It does not decode a real codec: it derives the "decoded" picture
// of each frame from the deterministic payload carried by the frame's units so
// hashes and pixel statistics are reproducible and damaged frames stay marked
// as damaged instead of passing for complete artifacts.
package render

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"

	"mediasync/internal/bitstream"
	"mediasync/internal/fault"
)

// FrameHash is the deterministic identity of one rendered frame.
type FrameHash struct {
	Index   int    `json:"index"`
	SHA256  string `json:"sha256"`
	Damaged bool   `json:"damaged"`
	// ByteRange locates the source bytes the frame was rendered from.
	ByteRange fault.ByteRange `json:"bytes"`
}

// Stats aggregates per-frame pixels.
type Stats struct {
	Frames   int     `json:"frames"`
	Width    int     `json:"width"`
	Height   int     `json:"height"`
	MeanR    float64 `json:"mean_r"`
	MeanG    float64 `json:"mean_g"`
	MeanB    float64 `json:"mean_b"`
	MeanLuma float64 `json:"mean_luma"`
	MinLuma  float64 `json:"min_luma"`
	MaxLuma  float64 `json:"max_luma"`
	Damaged  int     `json:"damaged_frames"`
	Complete bool    `json:"complete"`
}

// Render draws every scanned frame into an offscreen RGB buffer derived from
// the unit's payload, then computes hashes and pixel statistics. A frame whose
// unit set is incomplete is rendered as damaged and never counted as a complete
// artifact.
func Render(scan bitstream.ScanResult, data []byte, width, height int) (Stats, []FrameHash, fault.Report) {
	rep := fault.Report{Stage: "render"}
	st := Stats{Width: width, Height: height}
	if width <= 0 || height <= 0 || width*height > 1<<24 {
		rep.Add(fault.Fault{Kind: fault.KindIllegalLength,
			Detail: fmt.Sprintf("render dimensions %dx%d unsupported", width, height)})
		st.Complete = false
		return st, nil, rep
	}
	planes := width * height
	frameBytes := planes * 3
	img := make([]byte, frameBytes)
	var sums [3]int64
	var minL, maxL uint8
	minL = 255
	hashes := make([]FrameHash, 0, scan.Frames)

	// Group units by picture: a picture starts at every FirstSlice unit and
	// carries the units that follow it until the next picture start.
	type group struct {
		units []bitstream.Unit
	}
	var groups []group
	for _, u := range scan.Units {
		if u.FirstSlice {
			groups = append(groups, group{})
		}
		if len(groups) == 0 {
			continue
		}
		groups[len(groups)-1].units = append(groups[len(groups)-1].units, u)
	}

	for gi, grp := range groups {
		h := sha256.New()
		var lo, hi int64
		damaged := false
		for ui, u := range grp.units {
			if !u.Complete {
				damaged = true
			}
			if ui == 0 {
				lo, hi = u.Start, u.End
			} else {
				if u.Start < lo {
					lo = u.Start
				}
				if u.End > hi {
					hi = u.End
				}
			}
			h.Write([]byte{byte(u.Type)})
			if u.PayloadStart < u.End && u.PayloadStart < int64(len(data)) {
				h.Write(data[u.PayloadStart:u.End])
			}
		}
		sum := h.Sum(nil)
		if damaged {
			// Prefix damaged hashes so they can never match a healthy frame.
			sum = append([]byte("damaged:"), sum[:28]...)
		}
		hashes = append(hashes, FrameHash{Index: gi, SHA256: fmt.Sprintf("%x", sum),
			Damaged: damaged, ByteRange: fault.ByteRange{Start: lo, End: hi}})
		if damaged {
			st.Damaged++
			continue
		}
		fillPlane(img, width, height, sum, int64(gi))
		for p := 0; p < planes; p++ {
			r, g, b := img[p*3], img[p*3+1], img[p*3+2]
			sums[0] += int64(r)
			sums[1] += int64(g)
			sums[2] += int64(b)
			l := luma(r, g, b)
			if l < minL {
				minL = l
			}
			if l > maxL {
				maxL = l
			}
		}
		st.Frames++
	}
	if st.Frames > 0 {
		st.MeanR = float64(sums[0]) / float64(st.Frames*planes)
		st.MeanG = float64(sums[1]) / float64(st.Frames*planes)
		st.MeanB = float64(sums[2]) / float64(st.Frames*planes)
		st.MeanLuma = lumaFloat(st.MeanR, st.MeanG, st.MeanB)
		st.MinLuma, st.MaxLuma = float64(minL), float64(maxL)
	}
	st.Complete = st.Frames > 0 && st.Damaged == 0
	if st.Frames == 0 {
		rep.Add(fault.Fault{Kind: fault.KindTruncatedSegment, Detail: "no complete frame could be rendered"})
	}
	if st.Damaged > 0 {
		for _, fh := range hashes {
			if fh.Damaged {
				r := fh.ByteRange
				rep.Add(fault.Fault{Kind: fault.KindTruncatedSegment, Bytes: &r,
					Detail: fmt.Sprintf("frame %d rendered from incomplete units and marked damaged", fh.Index)})
			}
		}
	}
	if math.IsNaN(st.MeanR) || math.IsInf(st.MeanR, 0) {
		rep.Add(fault.Fault{Kind: fault.KindArtifactMismatch, Detail: "pixel mean is not finite"})
	}
	return st, hashes, rep
}

// fillPlane derives a deterministic gradient from the frame hash. The pattern
// is a pure function of the hash, so reruns are byte-identical.
func fillPlane(img []byte, w, h int, sum []byte, index int64) {
	seed := binary.BigEndian.Uint64(append(append([]byte{}, sum[:8]...), byte(index)))
	a := int(seed & 0xff)
	b := int((seed >> 8) & 0xff)
	c := int((seed >> 16) & 0xff)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			p := (y*w + x) * 3
			img[p] = byte((a + x*7 + y*3) & 0xff)
			img[p+1] = byte((b + x*5 + y*11) & 0xff)
			img[p+2] = byte((c + x*13 + y*2) & 0xff)
		}
	}
}

func luma(r, g, b byte) uint8 {
	return uint8((299*int(r) + 587*int(g) + 114*int(b)) / 1000)
}

func lumaFloat(r, g, b float64) float64 {
	return 0.299*r + 0.587*g + 0.114*b
}

// SequenceHash folds every frame hash into one value identifying a rendered
// sequence. Two sequences with identical content produce identical values.
func SequenceHash(hashes []FrameHash) string {
	h := sha256.New()
	for _, fh := range hashes {
		fmt.Fprintf(h, "%d:%s:%t;", fh.Index, fh.SHA256, fh.Damaged)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}
