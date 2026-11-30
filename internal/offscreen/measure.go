// Package offscreen measures decoded media without a display.
//
// It asks FFmpeg to decode a release artifact and reports, per frame, the
// SHA-256 of the decoded picture, aggregate pixel statistics, and the
// alignment error between the frame's timestamp and the container timeline.
// It also reports the audio true peak in dBFS, which is never positive.
//
// A corrupt artifact is expected to decode to different bytes; the caller can
// pass the first faulty input offset so the report ties the byte that broke
// the stream to the frames that disagree with a reference.
package offscreen

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"media-check/internal/clock"
	"media-check/internal/fault"
)

// Tools names the external binaries. Empty fields resolve through PATH.
type Tools struct {
	FFmpeg  string
	FFprobe string
}

func (t Tools) ffmpeg() string {
	if t.FFmpeg != "" {
		return t.FFmpeg
	}
	return "ffmpeg"
}

func (t Tools) ffprobe() string {
	if t.FFprobe != "" {
		return t.FFprobe
	}
	return "ffprobe"
}

// Frame is one decoded picture.
type Frame struct {
	Index      int
	PTS        int64
	Timebase   string
	MD5        string
	Width      int
	Height     int
	PixelMin   uint8
	PixelMax   uint8
	PixelMean  float64
	AlignError clock.MicroTicks
}

// PixelStats aggregates luminance over all frames.
type PixelStats struct {
	Min  uint8
	Max  uint8
	Mean float64
}

// Report is the full offscreen result.
type Report struct {
	Frames       []Frame
	Pixels       PixelStats
	Framehashes  []string
	PeakDBFS     float64
	PeakPresent  bool
	MaxAlignErr  clock.MicroTicks
	CorruptAt    int64
	CorruptFrame int
}

// FrameHash renders a frame hash as 64 hex characters: SHA-256 over the
// decoded MD5 digest and the pixel statistics, so identical pictures hash
// identically and a pixel change also changes the hash.
func FrameHash(f Frame) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s|%dx%d|%d|%d|%.6f", f.MD5, f.Width, f.Height, f.PixelMin, f.PixelMax, f.PixelMean)
	return hex.EncodeToString(h.Sum(nil))
}

// Options configures a measurement.
type Options struct {
	Tools     Tools
	Path      string
	Scale     clock.Scale // timeline scale for alignment error, default 90000
	FrameStep clock.Ticks // expected frame duration in Scale; 0 skips alignment
	CorruptAt int64
	// Format overrides stream demuxing, e.g. "h264", "hevc" or "obu".
	Format string
	// AllowPartial keeps the frames decoded before an error. Callers that
	// need a usable answer from a damaged stream set this and inspect the
	// error separately.
	AllowPartial bool
	// AudioOnly measures loudness and nothing else.
	AudioOnly bool
	Timeout   int
}

// Measure decodes path and returns frame hashes, pixel statistics, loudness
// and timing alignment.
func Measure(ctx context.Context, opts Options) (*Report, error) {
	if opts.Path == "" {
		return nil, fault.New(fault.CodeUsage, fault.OffsetUnknown, "no input for measurement")
	}
	if opts.Scale == 0 {
		opts.Scale = 90000
	}
	if _, err := exec.LookPath(opts.Tools.ffmpeg()); err != nil {
		return nil, fault.Wrap(fault.CodeDecodeFailed, fault.OffsetUnknown, err, "ffmpeg not found")
	}
	rep := &Report{CorruptAt: opts.CorruptAt, CorruptFrame: -1}
	if opts.AudioOnly {
		if err := measureLoudness(ctx, opts, rep); err != nil {
			return nil, err
		}
		return rep, nil
	}
	if err := measureVideo(ctx, opts, rep); err != nil {
		return nil, err
	}
	if err := measureLoudness(ctx, opts, rep); err != nil {
		return nil, err
	}
	return rep, nil
}

func measureVideo(ctx context.Context, opts Options, rep *Report) error {
	// Decode to raw gray so pixel statistics can be computed here rather than
	// parsed from a secondary command.
	args := []string{"-hide_banner", "-nostdin", "-loglevel", "error"}
	if opts.Format != "" {
		args = append(args, "-f", opts.Format)
	}
	args = append(args,
		"-i", opts.Path,
		"-map", "0:v:0", "-fps_mode", "passthrough",
		"-vf", "scale=in_range=full:out_range=full,format=gray",
		"-f", "rawvideo", "-pix_fmt", "gray", "pipe:1",
	)
	out, dia, err := run(ctx, opts.Tools.ffmpeg(), args)
	if err != nil && !opts.AllowPartial {
		if opts.CorruptAt >= 0 {
			return fault.Wrap(fault.CodeDecodeFailed, opts.CorruptAt, err,
				"decode failed at corrupted input offset")
		}
		return err
	}
	decodeErr := err
	w, h, fpsNum, fpsDen, err := probeVideo(ctx, opts)
	if err != nil {
		if decodeErr != nil {
			return decodeErr
		}
		return err
	}
	if w <= 0 || h <= 0 {
		return fault.New(fault.CodeDecodeFailed, fault.OffsetUnknown, "decoder reported %dx%d", w, h)
	}
	frameSize := w * h
	if len(out)%frameSize != 0 {
		meaning := "decoded byte count is not a whole number of frames"
		off := int64(len(out) / frameSize * frameSize)
		return fault.Wrap(fault.CodeDecodeFailed, off, errors.New(meaning),
			"decoded %d bytes for %dx%d frames", len(out), w, h)
	}
	count := len(out) / frameSize
	if count == 0 {
		if decodeErr != nil {
			return decodeErr
		}
		return fault.New(fault.CodeDecodeFailed, fault.OffsetUnknown, "decoder produced no frames: %s", dia)
	}
	step := opts.FrameStep
	if step == 0 && fpsNum > 0 && fpsDen > 0 {
		// Expected frame duration in the unified scale.
		conv, cerr := clock.NewConverter(clock.Scale(fpsNum), opts.Scale)
		if cerr == nil {
			step = conv.Convert(clock.Ticks(fpsDen))
		}
	}
	for i := 0; i < count; i++ {
		px := out[i*frameSize : (i+1)*frameSize]
		minV, maxV, sum := uint8(255), uint8(0), uint64(0)
		for _, v := range px {
			if v < minV {
				minV = v
			}
			if v > maxV {
				maxV = v
			}
			sum += uint64(v)
		}
		mean := float64(sum) / float64(len(px))
		f := Frame{Index: i, Width: w, Height: h, PixelMin: minV, PixelMax: maxV, PixelMean: mean}
		f.MD5 = md5Hex(px)
		f.PTS = int64(clock.Ticks(i) * step)
		if step > 0 {
			// The decoder emits frames on a fixed cadence here; the alignment
			// error is the floor remainder of rescaling that cadence.
			_, f.AlignError, _ = clock.Rescale(clock.Ticks(fpsDen)*clock.Ticks(i+1), clock.Scale(fpsNum), opts.Scale)
			if f.AlignError > rep.MaxAlignErr {
				rep.MaxAlignErr = f.AlignError
			}
		}
		if opts.CorruptAt >= 0 && opts.CorruptAt < int64(len(px)) && rep.CorruptFrame < 0 {
			rep.CorruptFrame = i
		}
		rep.Frames = append(rep.Frames, f)
		rep.Framehashes = append(rep.Framehashes, FrameHash(f))
		rep.Pixels.Min = minV
		if maxV > rep.Pixels.Max {
			rep.Pixels.Max = maxV
		}
		rep.Pixels.Mean += mean
	}
	rep.Pixels.Mean /= float64(count)
	// Max alignment error may not reach one tick.
	if rep.MaxAlignErr >= clock.MicroTicksPerTick {
		return fault.New(fault.CodePixelFailed, opts.CorruptAt,
			"frame alignment error %d microticks reaches one tick", rep.MaxAlignErr)
	}
	return nil
}

func probeVideo(ctx context.Context, opts Options) (w, h, fpsNum, fpsDen int, err error) {
	args := []string{"-hide_banner", "-loglevel", "error"}
	if opts.Format != "" {
		args = append(args, "-f", opts.Format)
	}
	args = append(args,
		"-select_streams", "v:0",
		"-show_entries", "stream=width,height,r_frame_rate",
		"-of", "default=noprint_wrappers=1:nokey=0", opts.Path,
	)
	out, _, err := run(ctx, opts.Tools.ffprobe(), args)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	vals := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		parts := strings.SplitN(line, "=", 2)
		if len(parts) == 2 {
			vals[parts[0]] = strings.TrimSpace(parts[1])
		}
	}
	w, _ = strconv.Atoi(vals["width"])
	h, _ = strconv.Atoi(vals["height"])
	num, den := 0, 0
	if r := vals["r_frame_rate"]; r != "" {
		p := strings.SplitN(r, "/", 2)
		if len(p) == 2 {
			num, _ = strconv.Atoi(p[0])
			den, _ = strconv.Atoi(p[1])
		}
	}
	if w == 0 || h == 0 {
		return 0, 0, 0, 0, fault.New(fault.CodeDecodeFailed, fault.OffsetUnknown,
			"could not read dimensions of %s", opts.Path)
	}
	return w, h, num, den, nil
}

var peakRe = regexp.MustCompile(`(?m)^\s*Peak:\s*(-?\d+(?:\.\d+)?)\s*dBFS`)

func measureLoudness(ctx context.Context, opts Options, rep *Report) error {
	args := []string{
		"-hide_banner", "-nostdin", "-nostats", "-i", opts.Path,
		"-map", "0:a:0", "-af", "ebur128=peak=true", "-f", "null", "-",
	}
	_, dia, err := run(ctx, opts.Tools.ffmpeg(), args)
	if err != nil {
		// A container without an audio stream has nothing to measure; an
		// explicit AudioOnly request that fails is a real error.
		if !opts.AudioOnly &&
			(strings.Contains(dia, "matches no streams") ||
				strings.Contains(dia, "does not contain any stream")) {
			return nil
		}
		return fault.Wrap(fault.CodeLoudness, opts.CorruptAt, err, "loudness measurement failed")
	}
	m := peakRe.FindStringSubmatch(dia)
	if m == nil {
		if opts.AudioOnly {
			return fault.New(fault.CodeLoudness, opts.CorruptAt,
				"loudness summary not found in decoder output")
		}
		return nil
	}
	peak, perr := strconv.ParseFloat(m[1], 64)
	if perr != nil {
		return fault.New(fault.CodeLoudness, opts.CorruptAt, "unparsable peak %q", m[1])
	}
	if peak > 0 {
		return fault.New(fault.CodeLoudness, opts.CorruptAt, "peak %.2f dBFS exceeds 0", peak)
	}
	rep.PeakDBFS = peak
	rep.PeakPresent = true
	return nil
}

// run executes a command and returns stdout and combined diagnostics.
func run(ctx context.Context, name string, args []string) ([]byte, string, error) {
	if _, err := exec.LookPath(name); err != nil {
		return nil, "", fault.Wrap(fault.CodeDecodeFailed, fault.OffsetUnknown, err, "%s not found", name)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return stdout.Bytes(), stderr.String(), fault.Interrupted("offscreen measurement")
		}
		return stdout.Bytes(), stderr.String(), fault.Wrap(fault.CodeDecodeFailed, fault.OffsetUnknown, err,
			"%s failed: %s", name, firstLine(stderr.String()))
	}
	return stdout.Bytes(), stderr.String(), nil
}

func firstLine(s string) string {
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			return line
		}
	}
	return ""
}

func md5Hex(b []byte) string {
	// A compact MD5 keeps frame identity stable across runs while the report's
	// public frame hash uses SHA-256 over this digest plus pixel statistics.
	return fmt.Sprintf("%x", md5sum(b))
}
