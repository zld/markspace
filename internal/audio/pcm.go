// Package audio computes loudness statistics for generated PCM samples. All
// accumulation is integer; dBFS conversion is the only floating-point step and
// is always finite because silence is mapped to a floor value.
package audio

import (
	"encoding/binary"
	"fmt"
	"math"

	"mediasync/internal/fault"
	"mediasync/internal/timeline"
)

// Format describes interleaved integer PCM.
type Format struct {
	SampleRate int `json:"sample_rate"`
	Channels   int `json:"channels"`
	// BitsPerSample is 8, 16, 24 or 32. 24-bit samples are stored packed in 3
	// bytes, little-endian, two's complement.
	BitsPerSample int `json:"bits_per_sample"`
}

// Validate checks the format against what the analyzer supports.
func (f Format) Validate() error {
	if f.SampleRate <= 0 || f.SampleRate > 384000 {
		return fmt.Errorf("audio: sample rate %d out of range", f.SampleRate)
	}
	if f.Channels <= 0 || f.Channels > 8 {
		return fmt.Errorf("audio: channel count %d out of range", f.Channels)
	}
	switch f.BitsPerSample {
	case 8, 16, 24, 32:
		return nil
	}
	return fmt.Errorf("audio: unsupported sample width %d", f.BitsPerSample)
}

// BytesPerSample returns the storage size of one sample.
func (f Format) BytesPerSample() int { return f.BitsPerSample / 8 }

// FrameSize returns the storage size of one interleaved frame.
func (f Format) FrameSize() int { return f.BytesPerSample() * f.Channels }

// Stats is the result of analysing a PCM buffer.
type Stats struct {
	Frames int `json:"frames"`
	// Peak is the largest absolute sample value, expressed on a signed scale
	// whose maximum is maxAbs.
	Peak int64 `json:"peak"`
	// MaxAbs is the largest positive representable amplitude; values of -128
	// in 8-bit PCM can exceed it by one.
	MaxAbs int64 `json:"max_abs"`
	// KnownMax is the smallest MaxAbs that covers every observed sample, so
	// full-scale material measures 0 dBFS rather than +0.0003 dBFS.
	KnownMax int64 `json:"known_max"`
	// RMS is the integer root-mean-square amplitude (rounded down).
	RMS int64 `json:"rms"`
	// PeakDBFS and RMSDBFS are derived; silence reports the floor.
	PeakDBFS float64 `json:"peak_dbfs"`
	RMSDBFS  float64 `json:"rms_dbfs"`
	// Clipped counts whole frames whose peak reaches full scale.
	Clipped int64 `json:"clipped_frames"`
	// DC is the integer mean sample value.
	DC int64 `json:"dc_offset"`
}

// SilenceFloorDBFS is reported instead of negative infinity for digital
// silence so every statistic stays a finite number.
const SilenceFloorDBFS = -144.0

// Analyze computes statistics for the PCM in data. A trailing partial frame is
// reported as truncation and excluded from the statistics.
func Analyze(data []byte, f Format) (Stats, fault.Report) {
	rep := fault.Report{Stage: "audio"}
	st := Stats{}
	if err := f.Validate(); err != nil {
		rep.Add(fault.Fault{Kind: fault.KindUnsupportedCodec, Detail: err.Error()})
		return st, rep
	}
	fs := f.FrameSize()
	bps := f.BytesPerSample()
	usable := len(data) - len(data)%fs
	if usable != len(data) {
		rep.Add(fault.Fault{Kind: fault.KindTruncatedSegment,
			Bytes:  &fault.ByteRange{Start: int64(usable), End: int64(len(data))},
			Detail: fmt.Sprintf("partial PCM frame of %d bytes discarded", len(data)-usable)})
	}
	nSamples := usable / bps
	if nSamples == 0 {
		st.MaxAbs = maxAbs(f.BitsPerSample)
		st.PeakDBFS, st.RMSDBFS = SilenceFloorDBFS, SilenceFloorDBFS
		return st, rep
	}
	st.Frames = usable / fs
	st.MaxAbs = maxAbs(f.BitsPerSample)

	var peak int64
	var sumSquares, sum uint64
	perFramePeak := int64(0)
	for i := 0; i < nSamples; i++ {
		v := readSample(data[i*bps:], f.BitsPerSample)
		a := v
		if a < 0 {
			a = -a
		}
		if a > peak {
			peak = a
		}
		if a > perFramePeak {
			perFramePeak = a
		}
		sumSquares += uint64(a * a)
		sum += uint64(v)
		if (i+1)%f.Channels == 0 {
			if perFramePeak >= st.MaxAbs {
				st.Clipped++
			}
			perFramePeak = 0
		}
	}
	st.Peak = peak
	st.KnownMax = st.MaxAbs
	if peak > st.KnownMax {
		// Saturating material refers to its own full scale so the result can
		// never exceed 0 dBFS.
		st.KnownMax = peak
	}
	st.RMS = int64(math.Sqrt(float64(sumSquares / uint64(nSamples))))
	st.DC = int64(sum) / int64(nSamples)
	st.PeakDBFS = dbfs(st.Peak, st.KnownMax)
	st.RMSDBFS = dbfs(st.RMS, st.KnownMax)
	return st, rep
}

func maxAbs(bits int) int64 {
	switch bits {
	case 32:
		return math.MaxInt32
	case 24:
		return 1<<23 - 1
	case 16:
		return 1<<15 - 1
	case 8:
		// 8-bit PCM is unsigned with zero at 128. The largest centred
		// magnitude is |0-128| = 128.
		return 128
	}
	return 0
}

// readSample decodes one signed little-endian sample.
func readSample(b []byte, bits int) int64 {
	switch bits {
	case 8:
		return int64(b[0]) - 128
	case 16:
		return int64(int16(binary.LittleEndian.Uint16(b)))
	case 24:
		v := int32(b[0]) | int32(b[1])<<8 | int32(b[2])<<16
		if v&0x800000 != 0 {
			v |= ^0xffffff
		}
		return int64(v)
	case 32:
		return int64(int32(binary.LittleEndian.Uint32(b)))
	}
	return 0
}

func dbfs(v, maxAbs int64) float64 {
	if v <= 0 || maxAbs <= 0 {
		return SilenceFloorDBFS
	}
	d := 20 * math.Log10(float64(v)/float64(maxAbs))
	if math.IsInf(d, 0) || math.IsNaN(d) {
		return SilenceFloorDBFS
	}
	if d < SilenceFloorDBFS {
		return SilenceFloorDBFS
	}
	return d
}

// Align compares the duration of a rendered PCM buffer with the duration the
// track declares. The buffer is measured in frames at f.SampleRate and mapped
// onto the track's timescale; the returned error is in track ticks. An
// over-tolerance mismatch is reported on the track's tick range.
func Align(frames int, f Format, timescale timeline.Rational, startTick, durationTick, tolerance int64) (errTicks int64, rep fault.Report) {
	rep.Stage = "audio"
	tr := fault.TickRange{Start: startTick, End: startTick + durationTick, Base: timescale.String()}
	if err := f.Validate(); err != nil {
		rep.Add(fault.Fault{Kind: fault.KindInvalidTimebase, Ticks: &tr, Detail: err.Error()})
		return 0, rep
	}
	bufferTicks, _, err := timeline.MustRational(int64(f.SampleRate), 1).ScaleTicks(int64(frames), timescale)
	if err != nil {
		rep.Add(fault.Fault{Kind: fault.KindOverflow, Ticks: &tr,
			Detail: fmt.Sprintf("mapping %d frames: %v", frames, err)})
		return 0, rep
	}
	errTicks = bufferTicks - durationTick
	if errTicks < 0 {
		errTicks = -errTicks
	}
	if errTicks > tolerance {
		rep.Add(fault.Fault{Kind: fault.KindAlignment, Ticks: &tr,
			Detail: fmt.Sprintf("PCM spans %d ticks, track declares %d (error %d)", bufferTicks, durationTick, errTicks)})
	}
	return errTicks, rep
}
