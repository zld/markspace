package evidence

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// makeClip renders a one-second clip with FFmpeg. It is skipped on hosts
// without an encoder; nothing in the test suite writes media by hand.
func makeClip(t *testing.T, dir string) string {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	p := filepath.Join(dir, "clip.ts")
	cmd := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=25:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=1",
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-preset", "ultrafast", "-x264-params", "threads=1",
		"-pix_fmt", "yuv420p", "-flags", "+bitexact", "-fflags", "+bitexact",
		"-c:a", "aac", "-b:a", "64k", "-f", "mpegts", p)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v: %s", err, out)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestMeasureProducesEvidence(t *testing.T) {
	dir := t.TempDir()
	clip := makeClip(t, dir)
	r, err := Measure(clip, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Decoded {
		t.Fatalf("not decoded: %s", r.Reason)
	}
	if r.Frames < 20 || r.Frames > 30 {
		t.Fatalf("frames = %d", r.Frames)
	}
	if len(r.FrameHashes) != r.Frames {
		t.Fatalf("hashes = %d, frames = %d", len(r.FrameHashes), r.Frames)
	}
	if r.PixelMean <= 0 || r.PixelStddev <= 0 {
		t.Fatalf("pixel stats = %v/%v", r.PixelMean, r.PixelStddev)
	}
	if r.LoudnessLUFS >= 0 || r.TruePeakDBFS >= 0 {
		t.Fatalf("audio levels = %v/%v", r.LoudnessLUFS, r.TruePeakDBFS)
	}
	if r.FramePeriodNS <= 0 {
		t.Fatalf("frame period = %d", r.FramePeriodNS)
	}
	if r.AlignmentErrNS > r.FramePeriodNS {
		t.Fatalf("alignment %d exceeds frame period %d", r.AlignmentErrNS, r.FramePeriodNS)
	}
}

func TestMeasureIsRepeatable(t *testing.T) {
	dir := t.TempDir()
	clip := makeClip(t, dir)
	a, err := Measure(clip, Options{})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Measure(clip, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if a.Frames != b.Frames || a.PixelMean != b.PixelMean {
		t.Fatalf("not repeatable: %+v vs %+v", a, b)
	}
	for i := range a.FrameHashes {
		if a.FrameHashes[i] != b.FrameHashes[i] {
			t.Fatalf("frame %d hash differs", i)
		}
	}
}

func TestNoDecodeReportsReason(t *testing.T) {
	r, err := Measure("ignored.ts", Options{NoDecode: true})
	if err != nil {
		t.Fatal(err)
	}
	if r.Decoded || r.Reason == "" {
		t.Fatalf("no-decode result = %+v", r)
	}
}

func TestParseAfter(t *testing.T) {
	text := "Summary:\n  Integrated loudness:\n    I:         -21.8 LUFS\n  True peak:\n    Peak:      -19.8 dBFS\n"
	if got := parseAfter(text, "I:", "LUFS"); got != -21.8 {
		t.Fatalf("I = %v", got)
	}
	if got := parseAfter(text, "Peak:", "dBFS"); got != -19.8 {
		t.Fatalf("Peak = %v", got)
	}
}
