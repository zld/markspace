package render

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"continuity/internal/fault"
)

// ffmpegAvailable reports whether the toolchain is present; tests that
// need real transcoding skip otherwise so the package stays unit-testable.
func ffmpegAvailable(t *testing.T) string {
	t.Helper()
	p, err := FFmpeg()
	if err != nil {
		t.Skipf("ffmpeg unavailable: %v", err)
	}
	return p
}

// makeSource generates a deterministic, high-complexity synthetic H.264
// clip with FFmpeg (test pattern blended with temporal noise) so target
// bitrate control has enough entropy to work accurately.
func makeSource(t *testing.T, dir string) string {
	t.Helper()
	ff := ffmpegAvailable(t)
	src := filepath.Join(dir, "src.mp4")
	cmd := exec.Command(ff, "-hide_banner", "-nostdin", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=640x480:rate=30:duration=3",
		"-f", "lavfi", "-i", "nullsrc=size=640x480:rate=30:duration=3",
		"-filter_complex",
		"[1:v]noise=alls=70:allf=t+u[n];[0:v][n]blend=all_mode=overlay:all_opacity=0.4[v]",
		"-map", "[v]",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-g", "30",
		"-b:v", "2000k", src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("source generation failed: %v\n%s", err, out)
	}
	return src
}

func TestAdjustReportsBitrate(t *testing.T) {
	dir := t.TempDir()
	src := makeSource(t, dir)
	out := filepath.Join(dir, "out.mp4")
	res, err := Adjust(context.Background(), src, out, AdjustParams{TargetKbps: 800})
	if err != nil {
		t.Fatal(err)
	}
	if res.Size == 0 || res.DurationMs <= 0 {
		t.Fatalf("result missing facts: %+v", res)
	}
	if res.ActualKbps <= 0 {
		t.Fatalf("actual bitrate must be positive: %+v", res)
	}
	if res.BitrateErrorPct() > 10.0 {
		t.Fatalf("bitrate error %.2f%% exceeds 10%% (target=%d actual=%d)",
			res.BitrateErrorPct(), res.TargetKbps, res.ActualKbps)
	}
	if info, err := os.Stat(out); err != nil || info.Size() == 0 {
		t.Fatalf("output not written: %v", err)
	}
	t.Logf("target=%d actual=%d err=%.2f%% duration=%.0fms",
		res.TargetKbps, res.ActualKbps, res.BitrateErrorPct(), res.DurationMs)
}

func TestAdjustRejectsBadTarget(t *testing.T) {
	dir := t.TempDir()
	src := makeSource(t, dir)
	for _, bad := range []int{0, -5, 200000} {
		if _, err := Adjust(context.Background(), src,
			filepath.Join(dir, "x.mp4"), AdjustParams{TargetKbps: bad});
			fault.CodeOf(err) != fault.CodeArg {
			t.Fatalf("target %d must be invalid_argument, got %v", bad, err)
		}
	}
}

func TestAdjustMissingInput(t *testing.T) {
	ffmpegAvailable(t)
	_, err := Adjust(context.Background(), "/nonexistent/seg.mp4",
		filepath.Join(t.TempDir(), "o.mp4"), AdjustParams{TargetKbps: 400})
	if err == nil {
		t.Fatal("missing input must error")
	}
}

func TestPSNRPositive(t *testing.T) {
	dir := t.TempDir()
	src := makeSource(t, dir)
	out := filepath.Join(dir, "out.mp4")
	if _, err := Adjust(context.Background(), src, out,
		AdjustParams{TargetKbps: 1500}); err != nil {
		t.Fatal(err)
	}
	db, err := PSNR(context.Background(), src, out)
	if err != nil {
		t.Fatal(err)
	}
	if db <= 0 {
		t.Fatalf("psnr must be positive, got %f", db)
	}
	t.Logf("psnr=%.2f dB", db)
}

func TestParsePSNR(t *testing.T) {
	log := "[Parsed_psnr_0 @ 0x...] PSNR y:38.1 u:40.2 v:41.3 average:39.05 min:35.0 max:45.0"
	v, err := parsePSNR(log)
	if err != nil || v != 39.05 {
		t.Fatalf("parse got %v err=%v", v, err)
	}
	if _, err := parsePSNR("no metric here"); fault.CodeOf(err) != fault.CodeTool {
		t.Fatalf("missing metric must be tool error, got %v", err)
	}
	inf, err := parsePSNR("PSNR average:inf")
	if err != nil || inf != 99.0 {
		t.Fatalf("inf handling wrong: %v %v", inf, err)
	}
}

func TestBitrateErrorPct(t *testing.T) {
	r := &Result{TargetKbps: 800, ActualKbps: 720}
	if got := r.BitrateErrorPct(); got != 10.0 {
		t.Fatalf("want 10%%, got %f", got)
	}
}
