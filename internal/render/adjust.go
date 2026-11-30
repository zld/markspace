// Package render performs target-bitrate adjustment through the local
// FFmpeg binary and reports the achieved bitrate from the produced
// container. It never assumes success: a non-zero FFmpeg exit, a missing
// output or an unparseable duration all become located errors. The
// package also computes PSNR against a reference for quality reporting.
package render

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"continuity/internal/fault"
	"continuity/internal/probe"
)

// AdjustParams configures one render.
type AdjustParams struct {
	TargetKbps int
	Codec      string // "h264" (default) or "hevc"
}

// Result summarizes a completed render.
type Result struct {
	OutputPath  string
	Size        int64
	DurationMs  float64
	TargetKbps  int
	ActualKbps  int
}

// BitrateErrorPct returns the absolute deviation of achieved from target
// as a percentage of the target.
func (r *Result) BitrateErrorPct() float64 {
	if r.TargetKbps == 0 {
		return 0
	}
	return float64(absInt(r.ActualKbps-r.TargetKbps)) * 100 / float64(r.TargetKbps)
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// toolPath resolves the FFmpeg/ffprobe binary, honoring an override.
func toolPath(envVar, binary string) (string, error) {
	if p := os.Getenv(envVar); p != "" {
		if _, err := os.Stat(p); err != nil {
			return "", fault.New(fault.CodeTool, "%s points to missing binary: %s", envVar, p)
		}
		return p, nil
	}
	p, err := exec.LookPath(binary)
	if err != nil {
		return "", fault.New(fault.CodeTool, "%s not found on PATH: %v", binary, err)
	}
	return p, nil
}

// FFmpeg resolves the ffmpeg executable.
func FFmpeg() (string, error) { return toolPath("CONTINUITY_FFMPEG", "ffmpeg") }

// FFprobe resolves the ffprobe executable.
func FFprobe() (string, error) { return toolPath("CONTINUITY_FFPROBE", "ffprobe") }

// Adjust transcodes input to output at the target video bitrate. The
// caller owns output placement; Adjust only writes that exact path via
// FFmpeg's atomic-enough -y behavior into a name the store controls.
func Adjust(ctx context.Context, input, output string, p AdjustParams) (*Result, error) {
	if p.TargetKbps <= 0 || p.TargetKbps > 100_000 {
		return nil, fault.New(fault.CodeArg,
			"target_kbps out of range (1..100000): %d", p.TargetKbps)
	}
	if _, err := os.Stat(input); err != nil {
		return nil, fault.WithPath(err, input)
	}
	ff, err := FFmpeg()
	if err != nil {
		return nil, err
	}
	encoder := "libx264"
	if p.Codec == "hevc" {
		encoder = "libx265"
	} else if p.Codec != "" && p.Codec != "h264" {
		return nil, fault.New(fault.CodeArg, "unsupported codec %q", p.Codec)
	}

	// Two-pass encoding hits the target bitrate accurately even for
	// simple content. Each invocation gets its own pass-log directory so
	// concurrent renders never share x264 statistics files.
	passDir, err := os.MkdirTemp("", "continuity-pass-")
	if err != nil {
		return nil, fault.WithPath(err, "")
	}
	defer os.RemoveAll(passDir)
	passLog := filepath.Join(passDir, "pass")
	kbps := strconv.Itoa(p.TargetKbps)

	// Pass 1: analysis only, no media output.
	pass1 := exec.CommandContext(ctx, ff,
		"-hide_banner", "-nostdin", "-y",
		"-i", input,
		"-c:v", encoder,
		"-b:v", kbps+"k",
		"-preset", "veryfast",
		"-pass", "1", "-passlogfile", passLog,
		"-an", "-f", "null", os.DevNull,
	)
	var err1 strings.Builder
	pass1.Stderr = &err1
	if err := pass1.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fault.New(fault.CodeCanceled, "render pass 1 canceled: %v", ctx.Err())
		}
		return nil, fault.New(fault.CodeTool,
			"ffmpeg pass 1 failed for %s: %v; %s", input, err, tail(err1.String()))
	}

	// Pass 2: the actual transcode into the staging file. -f mp4 is
	// required because staging names carry a .tmp suffix.
	pass2 := exec.CommandContext(ctx, ff,
		"-hide_banner", "-nostdin", "-y",
		"-i", input,
		"-c:v", encoder,
		"-b:v", kbps+"k",
		"-maxrate", kbps+"k",
		"-bufsize", strconv.Itoa(p.TargetKbps*2)+"k",
		"-preset", "veryfast",
		"-pix_fmt", "yuv420p",
		"-pass", "2", "-passlogfile", passLog,
		"-movflags", "+faststart",
		"-an", "-f", "mp4",
		output,
	)
	var err2 strings.Builder
	pass2.Stderr = &err2
	if err := pass2.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fault.New(fault.CodeCanceled, "render canceled: %v", ctx.Err())
		}
		return nil, fault.New(fault.CodeTool,
			"ffmpeg pass 2 failed for %s: %v; %s", input, err, tail(err2.String()))
	}

	info, err := os.Stat(output)
	if err != nil {
		return nil, fault.WithPath(err, output)
	}
	if info.Size() == 0 {
		return nil, fault.New(fault.CodeTruncated, "render produced empty output: %s", output)
	}
	// Read the output duration through our own validated probe so the
	// bitrate figure is independent of ffmpeg's text logging.
	probed, err := probe.Open(output)
	if err != nil {
		return nil, err
	}
	durationSec := 0.0
	if probed.MovieScale > 0 && probed.MovieDur > 0 {
		durationSec = float64(probed.MovieDur) / float64(probed.MovieScale)
	}
	if durationSec <= 0 {
		return nil, fault.New(fault.CodeZeroDuration,
			"render output has zero duration: %s", output)
	}
	actual := int(float64(info.Size())*8 / durationSec / 1000.0)
	if actual <= 0 {
		return nil, fault.New(fault.CodeTool, "computed non-positive bitrate for %s", output)
	}
	return &Result{
		OutputPath: output,
		Size:       info.Size(),
		DurationMs: durationSec * 1000,
		TargetKbps: p.TargetKbps,
		ActualKbps: actual,
	}, nil
}

// tail keeps the last portion of a possibly long stderr log.
func tail(s string) string {
	const max = 600
	if len(s) <= max {
		return s
	}
	return "..." + s[len(s)-max:]
}
