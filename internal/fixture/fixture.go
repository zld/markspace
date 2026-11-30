// Package fixture generates deterministic Matroska/WebM-like test material.
// No external media files are used: every byte is synthesized so the suite is
// fully offline and reproducible.
package fixture

import (
	"encoding/binary"
	"math"

	"mediacore/internal/ebml"
)

// Case names produced by the generator.
const (
	CaseValid           = "valid"
	CaseTruncatedVINT   = "truncated-vint"
	CaseOutOfBounds     = "out-of-bounds"
	CaseDuplicate       = "duplicate-block"
	CaseReplace         = "replace"
	CaseMetadataChange  = "metadata-change"
	CaseContainerChange = "container-change"
	CaseUnknownLength   = "unknown-length"
	CaseSilence         = "silence"
	CaseClipping        = "clipping"
)

// AllCases is the complete fixture set for "--case all".
var AllCases = []string{
	CaseValid, CaseTruncatedVINT, CaseOutOfBounds, CaseDuplicate,
	CaseReplace, CaseMetadataChange, CaseContainerChange, CaseUnknownLength,
	CaseSilence, CaseClipping,
}

// Builder assembles EBML elements incrementally.
type Builder struct {
	buf []byte
}

// Bytes returns the assembled document.
func (b *Builder) Bytes() []byte { return append([]byte(nil), b.buf...) }

func (b *Builder) writeRaw(p []byte) { b.buf = append(b.buf, p...) }

// Element writes a known-size element.
func (b *Builder) Element(id uint32, body []byte) {
	b.writeRaw(ebml.EncodeElementID(id))
	b.writeRaw(ebml.EncodeVINT(uint64(len(body))))
	b.writeRaw(body)
}

// UnknownElement writes an element whose size is the unknown marker.
func (b *Builder) UnknownElement(id uint32, body []byte) {
	b.writeRaw(ebml.EncodeElementID(id))
	b.writeRaw(ebml.EncodeVINTWidth(0, 1, true))
	b.writeRaw(body)
}

func uintBody(v uint64) []byte {
	var body []byte
	for x := v; x > 0; x >>= 8 {
		body = append([]byte{byte(x)}, body...)
	}
	if v == 0 {
		body = []byte{0}
	}
	return body
}

func float64Body(f float64) []byte {
	body := make([]byte, 8)
	binary.BigEndian.PutUint64(body, math.Float64bits(f))
	return body
}

func stringBody(s string) []byte { return []byte(s) }

// block builds an unlaced SimpleBlock body: track VINT, int16 rel timecode,
// flags, then PCM-16 little-endian frame bytes.
func block(track uint64, rel int16, pcm []int16) []byte {
	out := append(ebml.EncodeVINT(track), byte(rel>>8), byte(rel), 0x80)
	for _, s := range pcm {
		var v [2]byte
		binary.LittleEndian.PutUint16(v[:], uint16(s))
		out = append(out, v[0], v[1])
	}
	return out
}

// tonePCM produces one channel of a deterministic sine at the given rate.
func tonePCM(rate int, frames int, freq float64, amp int16) []int16 {
	out := make([]int16, frames)
	for i := range out {
		out[i] = int16(math.Round(float64(amp) *
			math.Sin(2*math.Pi*freq*float64(i)/float64(rate))))
	}
	return out
}

// interleave merges per-channel PCM into interleaved samples.
func interleave(chans ...[]int16) []int16 {
	frames := len(chans[0])
	out := make([]int16, frames*len(chans))
	for f := 0; f < frames; f++ {
		for c, ch := range chans {
			out[f*len(chans)+c] = ch[f]
		}
	}
	return out
}

// Spec controls one generated document.
type Spec struct {
	MaterialUID    string
	MetaSeed       string
	Rate           float64
	Channels       uint64
	Scale          uint64
	Tracks         int
	BlocksPerTrack int
	UnknownSegment bool
	// Silence makes every block carry digital-zero PCM instead of a tone.
	Silence bool
	// Clipping makes every block carry full-scale PCM at the 16-bit rail.
	Clipping bool
}

// DefaultSpec returns the baseline valid material parameters.
func DefaultSpec() Spec {
	return Spec{
		MaterialUID: "mat-0001", MetaSeed: "meta-v1",
		Rate: 24000, Channels: 1, Scale: 1_000_000,
		Tracks: 2, BlocksPerTrack: 4,
	}
}

// header builds the top-level EBML header. The Matroska Info element lives
// inside the Segment and is emitted by Build, not here.
func (b *Builder) header(s Spec) {
	var hb Builder
	hb.Element(ebml.IDMuxingApp, stringBody("mediacore-fixture"))
	hb.Element(ebml.IDWritingApp, stringBody("mediacore-1"))
	b.Element(ebml.IDEBMLHeader, hb.Bytes())
}

// tracks builds the Tracks section with one or more audio TrackEntries.
func (b *Builder) tracks(s Spec) {
	var tb Builder
	for t := 1; t <= s.Tracks; t++ {
		var te Builder
		te.Element(ebml.IDTrackNumber, uintBody(uint64(t)))
		te.Element(ebml.IDTrackUID, uintBody(uint64(100+t)))
		te.Element(ebml.IDTrackType, uintBody(ebml.TrackTypeAudio))
		te.Element(ebml.IDCodecID, stringBody("A_PCM/INT/LIT"))
		te.Element(ebml.IDName, stringBody("fixture-audio"))
		var ab Builder
		ab.Element(ebml.IDSamplingFreq, float64Body(s.Rate))
		ab.Element(ebml.IDChannels, uintBody(s.Channels))
		ab.Element(ebml.IDBitDepth, uintBody(16))
		te.Element(ebml.IDAudio, ab.Bytes())
		tb.Element(ebml.IDTrackEntry, te.Bytes())
	}
	b.Element(ebml.IDTracks, tb.Bytes())
}

// clusters builds one cluster per track with deterministic timecodes and
// PCM-16 blocks.
func (b *Builder) clusters(s Spec) {
	framesPerBlock := int(s.Rate / 10) // 100 ms blocks
	for t := 1; t <= s.Tracks; t++ {
		var cb Builder
		baseTC := int64((t - 1) * 100) // staggered per track
		cb.Element(ebml.IDTimecode, uintBody(uint64(baseTC)))
		for k := 0; k < s.BlocksPerTrack; k++ {
			var chans [][]int16
			amp := int16(4000)
			if s.Silence {
				amp = 0
			}
			if s.Clipping {
				amp = math.MaxInt16
			}
			for c := 0; c < int(s.Channels); c++ {
				chans = append(chans, tonePCM(int(s.Rate), framesPerBlock,
					300+float64(t)*40+float64(c)*15, amp))
			}
			pcm := interleave(chans...)
			rel := int16(k * 100)
			cb.Element(ebml.IDSimpleBlock, block(uint64(t), rel, pcm))
		}
		b.Element(ebml.IDCluster, cb.Bytes())
	}
}

// Build assembles a complete document from a spec.
func Build(s Spec) []byte {
	var b Builder
	b.header(s)
	var seg Builder
	// Re-emit Info inside the Segment where Matroska expects it.
	var info Builder
	info.Element(ebml.IDTimestampScale, uintBody(s.Scale))
	info.Element(ebml.IDMaterialUID, stringBody(s.MaterialUID))
	info.Element(ebml.IDMetadataFingerprint, stringBody(s.MetaSeed))
	info.Element(ebml.IDDuration, float64Body(float64(s.BlocksPerTrack)*0.1))
	if s.UnknownSegment {
		seg.UnknownElement(ebml.IDInfo, info.Bytes())
	} else {
		seg.Element(ebml.IDInfo, info.Bytes())
	}
	seg.tracks(s)
	seg.clusters(s)
	if s.UnknownSegment {
		b.UnknownElement(ebml.IDSegment, seg.Bytes())
	} else {
		b.Element(ebml.IDSegment, seg.Bytes())
	}
	return b.Bytes()
}
