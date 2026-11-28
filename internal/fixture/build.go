// Package fixture builds a self-contained synthetic asset set from a seed:
// raw video bitstream, keyframe index, SRT subtitles, RTP dialogue, an SFX
// click track, generated PCM, and an MP4 container written with go-mp4. Every
// byte is derived from the seed, so no external media is referenced.
package fixture

import (
	"bytes"
	"fmt"
	"math/rand"

	"mediasync/internal/bitstream"
)

// Spec describes the asset set to generate.
type Spec struct {
	Seed          int64
	Frames        int
	KeyInterval   int
	FPS           int
	Width         int
	Height        int
	SampleRate    int
	Channels      int
	BitsPerSample int
	// Seconds of timeline covered by the asset set.
	Seconds int
	// EventDurationTicks is the declared dialogue/effect event length on the
	// 1000 Hz event timeline.
	EventDurationTicks int64
	Codec              bitstream.Codec
}

// DefaultSpec returns the spec used by the demo command.
func DefaultSpec(seed int64) Spec {
	return Spec{
		Seed:               seed,
		Frames:             48,
		KeyInterval:        12,
		FPS:                24,
		Width:              64,
		Height:             36,
		SampleRate:         48000,
		Channels:           1,
		BitsPerSample:      16,
		Seconds:            2,
		EventDurationTicks: 250,
		Codec:              bitstream.CodecH264,
	}
}

// Validate checks the spec against the limits the scanners and analyzers
// enforce.
func (s Spec) Validate() error {
	switch {
	case s.Frames <= 0 || s.Frames > 100000:
		return fmt.Errorf("fixture: frames %d out of range", s.Frames)
	case s.KeyInterval <= 0 || s.KeyInterval > s.Frames:
		return fmt.Errorf("fixture: key interval %d out of range", s.KeyInterval)
	case s.FPS <= 0 || s.FPS > 1000:
		return fmt.Errorf("fixture: fps %d out of range", s.FPS)
	case s.Width <= 0 || s.Height <= 0 || s.Width*s.Height > 1<<22:
		return fmt.Errorf("fixture: frame size %dx%d out of range", s.Width, s.Height)
	case s.SampleRate <= 0 || s.Channels <= 0:
		return fmt.Errorf("fixture: invalid audio format")
	case s.Codec != bitstream.CodecH264 && s.Codec != bitstream.CodecH265 && s.Codec != bitstream.CodecAV1:
		return fmt.Errorf("fixture: unsupported codec %q", s.Codec)
	}
	return nil
}

// Track IDs shared by the manifest, the track graph and the report.
const (
	TrackVideo    uint32 = 1 // raw bitstream
	TrackAudio    uint32 = 2 // RTP dialogue
	TrackSubtitle uint32 = 3 // SRT cues
	TrackDialogue uint32 = 4 // event timeline for spoken lines
	TrackSFX      uint32 = 5 // PCM effects
)

// VideoTicksPerSecond is the video track timescale.
const VideoTicksPerSecond = 90000

// AudioTicksPerSecond is the dialogue track timescale (RTP clock).
const AudioTicksPerSecond = 90000

// SubtitleTicksPerSecond is the subtitle track timescale (milliseconds).
const SubtitleTicksPerSecond = 1000

// PCMTimescale is the SFX/dialogue PCM track timescale.
const PCMTimescale = 48000

// Build returns the raw video stream for the spec.
func (s Spec) Build() []byte {
	switch s.Codec {
	case bitstream.CodecH265:
		return bitstream.BuildH265(s.Seed, s.Frames, s.KeyInterval)
	case bitstream.CodecAV1:
		return bitstream.BuildAV1(s.Seed, s.Frames, s.KeyInterval)
	default:
		return bitstream.BuildH264(s.Seed, s.Frames, s.KeyInterval)
	}
}

// FrameDurationTicks is the video frame duration at the video timescale.
func (s Spec) FrameDurationTicks() int64 {
	return int64(VideoTicksPerSecond) / int64(s.FPS)
}

// KeyframeSampleDuration is the pts spacing between keyframes, in video ticks.
func (s Spec) KeyframeSampleDuration() int64 {
	return int64(s.KeyInterval) * s.FrameDurationTicks()
}

// SFXRate is the click-track frequency in Hz; it is deterministic so the
// rendered peak is reproducible.
const SFXRate = 1000.0

// BuildPCM renders an interleaved click track. Each effect cue from
// timelineCues produces a decaying sine burst at its start tick, so the PCM
// can be checked for energy exactly where the timeline says a sound lives.
func BuildPCM(spec Spec) []byte {
	rng := rand.New(rand.NewSource(spec.Seed))
	nFrames := spec.SampleRate * spec.Seconds
	amp := 0.125 + 0.375*rng.Float64()
	bps := spec.BitsPerSample / 8
	out := make([]byte, nFrames*spec.Channels*bps)
	_, sounds := timelineCues(spec)
	for _, cue := range sounds {
		startFrame := int(cue.Start * int64(spec.SampleRate) / PCMTimescale)
		lenFrames := int((cue.End - cue.Start) * int64(spec.SampleRate) / PCMTimescale)
		for i := 0; i < lenFrames && startFrame+i < nFrames; i++ {
			env := 1.0 - float64(i)/float64(lenFrames)
			phase := 2 * 3.141592653589793 * SFXRate * float64(i) / float64(spec.SampleRate)
			v := int16(amp * 32767 * env * sinApprox(phase))
			for c := 0; c < spec.Channels; c++ {
				off := ((startFrame+i)*spec.Channels + c) * bps
				out[off] = byte(uint16(v))
				out[off+1] = byte(uint16(v) >> 8)
			}
		}
	}
	return out
}

// sinApprox is math.Sin; it is a separate function so the renderer's
// determinism does not depend on compiler-inlined math.
func sinApprox(x float64) float64 {
	// Range-reduce to [-pi, pi] then use a 7th-order Taylor polynomial.
	const twoPi = 2 * 3.141592653589793
	for x > 3.141592653589793 {
		x -= twoPi
	}
	for x < -3.141592653589793 {
		x += twoPi
	}
	x2 := x * x
	return x * (1 - x2/6*(1-x2/20*(1-x2/42*(1-x2/72))))
}

// DeterministicBytes returns n pseudo-random bytes from seed.
func DeterministicBytes(seed int64, n int) []byte {
	rng := rand.New(rand.NewSource(seed))
	b := make([]byte, n)
	rng.Read(b)
	return b
}

// buffer is a tiny helper for assembling text fixtures.
type buffer struct{ bytes.Buffer }
