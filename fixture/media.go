// Package fixture generates the deterministic, fully synthetic media samples
// used by every demo and acceptance run. Nothing here reads external files:
// pixels, audio samples, packetization and damage are all derived from fixed
// seeds so repeated runs produce byte-identical artifacts.
package fixture

import (
	"encoding/binary"
	"math"

	"streamcheck/timeline"
)

// Layout constants of the supported subset. The timeline is nine seconds long,
// split into three three-second segments shared by every rendition.
const (
	Segments         = 3
	SegmentSeconds   = 3
	VideoTimeScale   = 30000
	AudioTimeScale   = 48000
	CommonPerSegment = 270000 // 3 s on the 90 kHz common clock
	FramesPerSegment = 30
	FrameCount       = Segments * FramesPerSegment
	KeyFrameStride   = FramesPerSegment
	AudioBlock       = 1024 // samples per audio packet/block
)

// Rendition IDs.
const (
	RenditionHigh = "video-hi"
	RenditionLow  = "video-lo"
)

// Frame is one synthetic video frame in raw, off-screen form.
type Frame struct {
	Index    int
	Keyframe bool
	Width    int
	Height   int
	Y        []byte // grayscale pixels, width*height bytes
	Payload  []byte // in-band sample bytes written into MP4/RTP
}

// AudioBlockT is one synthetic PCM-derived audio block.
type AudioBlockT struct {
	Index   int
	Samples []int16 // 48 kHz mono
	Payload []byte  // deterministic 16-bit little-endian encoding
}

// Source holds the deterministic raw media of one rendition.
type Source struct {
	Rendition string
	Width     int
	Height    int
	Frames    []Frame
	Audio     []AudioBlockT
}

// pixelValue derives one deterministic grayscale pixel from frame index and
// pixel position. It stays in [0,255] without any random source.
func pixelValue(frame, width, height, x, y int) byte {
	v := (frame*7 + x*3 + y*5 + (x^y)*11) & 0xFF
	return byte(v)
}

// buildFrame renders one frame and its self-contained payload. The payload
// starts with a 4-byte big-endian frame header (index, flags, width, height
// packed) followed by the grayscale bytes, optionally prefixed by an SEI NAL
// marker for key frames so in-band SEI parsing has real bytes to find.
func buildFrame(rendition string, idx, width, height int) Frame {
	f := Frame{Index: idx, Keyframe: idx%KeyFrameStride == 0, Width: width, Height: height}
	f.Y = make([]byte, width*height)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			f.Y[y*width+x] = pixelValue(idx, width, height, x, y)
		}
	}
	header := make([]byte, 4)
	flags := byte(0)
	if f.Keyframe {
		flags = 1
	}
	header[0] = byte(idx >> 8)
	header[1] = byte(idx)
	header[2] = flags
	header[3] = byte(width ^ height)
	if f.Keyframe {
		sei := buildSEI(idx)
		f.Payload = append(f.Payload, sei...)
	}
	f.Payload = append(f.Payload, header...)
	f.Payload = append(f.Payload, f.Y...)
	return f
}

// buildSEI emits a minimal, deterministic user-data SEI NAL unit:
// start code, nal type 6, payload type 5, one length byte, payload bytes.
func buildSEI(frameIdx int) []byte {
	out := []byte{0x00, 0x00, 0x00, 0x01, 0x06, 0x05}
	out = append(out, byte(4)) // payload length 4
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], uint32(0x5E100000|frameIdx))
	return append(out, b[:]...)
}

// audioSample derives one deterministic PCM sample in [-32767,32767].
func audioSample(block, i int) int16 {
	phase := float64(block*AudioBlock+i) / 48000.0
	v := 0.6 * math.Sin(2*math.Pi*440*phase)
	return int16(math.Round(v * 32767))
}

func buildAudioBlock(idx int) AudioBlockT {
	b := AudioBlockT{Index: idx, Samples: make([]int16, AudioBlock)}
	b.Payload = make([]byte, AudioBlock*2)
	for i := range b.Samples {
		s := audioSample(idx, i)
		b.Samples[i] = s
		binary.LittleEndian.PutUint16(b.Payload[i*2:], uint16(s))
	}
	return b
}

// BuildSource renders the complete deterministic raw media for one rendition.
func BuildSource(rendition string, width, height int) *Source {
	s := &Source{Rendition: rendition, Width: width, Height: height}
	s.Frames = make([]Frame, FrameCount)
	for i := range s.Frames {
		s.Frames[i] = buildFrame(rendition, i, width, height)
	}
	// Nine seconds of 48 kHz audio split into fixed 1024-sample blocks.
	blocks := (48000 * SegmentSeconds * Segments) / AudioBlock
	s.Audio = make([]AudioBlockT, blocks)
	for i := range s.Audio {
		s.Audio[i] = buildAudioBlock(i)
	}
	return s
}

// VideoTimeBase returns the native video rate (30000/1).
func VideoTimeBase() timeline.Rate { return timeline.Rate{Num: VideoTimeScale, Den: 1} }

// AudioTimeBase returns the native audio rate (48000/1).
func AudioTimeBase() timeline.Rate { return timeline.Rate{Num: AudioTimeScale, Den: 1} }

// FrameDuration returns the native (VFR) duration of a frame. Even frames run
// 2400 and odd frames 3600 video ticks; each pair sums to 6000 and the 30
// frames of a segment total exactly 90000 video ticks = 270000 common ticks,
// i.e. three seconds at the 30 kHz time base. The alternating durations give
// real variable frame spacing while keeping every segment boundary exact.
func FrameDuration(idx int) uint32 {
	if idx%2 == 0 {
		return 2400
	}
	return 3600
}
