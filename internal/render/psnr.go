package render

import (
	"context"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"continuity/internal/fault"
)

// psnrLine captures the per-stream summary emitted by the psnr filter,
// e.g. "PSNR y:38.10 u:40.20 v:41.02 average:39.05 min:... max:...".
var psnrAverage = regexp.MustCompile(`average:([0-9]+(?:\.[0-9]+)?|\s*inf)`)

// PSNR computes the peak signal-to-noise ratio (dB) between a reference
// clip and a distorted render using FFmpeg's lavfi psnr filter. It
// returns the component-averaged value. Both inputs must be decodable
// and share the same frame geometry; a filter failure is a tool error.
func PSNR(ctx context.Context, reference, distorted string) (float64, error) {
	ff, err := FFmpeg()
	if err != nil {
		return 0, err
	}
	args := []string{
		"-hide_banner", "-nostdin",
		"-i", distorted,
		"-i", reference,
		"-lavfi", "psnr",
		"-f", "null", "-",
	}
	cmd := exec.CommandContext(ctx, ff, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return 0, fault.New(fault.CodeCanceled, "psnr canceled: %v", ctx.Err())
		}
		return 0, fault.New(fault.CodeTool,
			"psnr computation failed: %v; %s", err, tail(stderr.String()))
	}
	return parsePSNR(stderr.String())
}

func parsePSNR(log string) (float64, error) {
	matches := psnrAverage.FindAllStringSubmatch(log, -1)
	if len(matches) == 0 {
		return 0, fault.New(fault.CodeTool, "psnr average missing from ffmpeg log")
	}
	// The final summary line is the authoritative stream average.
	last := matches[len(matches)-1][1]
	if strings.TrimSpace(last) == "inf" {
		// Identical frames: represent as a very large finite value so the
		// number stays JSON-serializable while clearly exceeding the bar.
		return 99.0, nil
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(last), 64)
	if err != nil {
		return 0, fault.New(fault.CodeTool, "unparseable psnr %q: %v", last, err)
	}
	if v <= 0 {
		return 0, fault.New(fault.CodeTool, "non-positive psnr %f", v)
	}
	return v, nil
}
