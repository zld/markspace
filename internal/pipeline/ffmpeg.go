package pipeline

import (
	"context"

	"continuity/internal/render"
)

// FFmpegRenderer adapts the render package to the pipeline.Renderer
// interface using the local FFmpeg binary.
type FFmpegRenderer struct{}

// NewFFmpegRenderer returns the production renderer.
func NewFFmpegRenderer() FFmpegRenderer { return FFmpegRenderer{} }

// Adjust invokes FFmpeg target-bitrate adjustment.
func (FFmpegRenderer) Adjust(ctx context.Context, input, output string, targetKbps int, codec string) (*RenderOutcome, error) {
	res, err := render.Adjust(ctx, input, output, render.AdjustParams{
		TargetKbps: targetKbps,
		Codec:      codec,
	})
	if err != nil {
		return nil, err
	}
	return &RenderOutcome{
		Size:       res.Size,
		DurationMs: res.DurationMs,
		ActualKbps: res.ActualKbps,
	}, nil
}

// PSNR computes PSNR against the reference.
func (FFmpegRenderer) PSNR(ctx context.Context, reference, distorted string) (float64, error) {
	return render.PSNR(ctx, reference, distorted)
}
