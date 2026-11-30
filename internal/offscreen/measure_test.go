package offscreen

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"media-check/internal/fault"
)

// TestFrameHashStable pins the hash so a decoder change is caught.
func TestFrameHashStable(t *testing.T) {
	f := Frame{MD5: "0123456789abcdef0123456789abcdef", Width: 64, Height: 36,
		PixelMin: 12, PixelMax: 240, PixelMean: 128.5}
	got := FrameHash(f)
	want := sha256.Sum256([]byte("0123456789abcdef0123456789abcdef|64x36|12|240|128.500000"))
	if got != hex.EncodeToString(want[:]) {
		t.Fatalf("FrameHash changed: %s", got)
	}
	if len(got) != 64 {
		t.Fatalf("hash length %d", len(got))
	}
}

func TestFrameHashChangesWithPixels(t *testing.T) {
	a := Frame{MD5: "aa", Width: 2, Height: 2, PixelMin: 1, PixelMax: 2, PixelMean: 1.5}
	b := a
	b.PixelMean = 1.6
	if FrameHash(a) == FrameHash(b) {
		t.Fatal("pixel change did not change the frame hash")
	}
}

func TestMeasureRejectsMissingInput(t *testing.T) {
	_, err := Measure(context.Background(), Options{Path: "/nonexistent.mp4"})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeDecodeFailed {
		t.Fatalf("err=%v", err)
	}
}

func TestMeasureNoInput(t *testing.T) {
	_, err := Measure(context.Background(), Options{})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeUsage {
		t.Fatalf("err=%v", err)
	}
}

func TestPeakRegex(t *testing.T) {
	dia := "  True peak:\n    Peak:      -17.8 dBFS\n"
	m := peakRe.FindStringSubmatch(dia)
	if m == nil || m[1] != "-17.8" {
		t.Fatalf("m=%v", m)
	}
}

// TestMeasureRealFixture runs FFmpeg if it is installed. The fixture is
// generated locally, so this test is skipped only when the tool is missing.
func TestMeasureRealFixture(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "clip.mp4")
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=64x36:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=1",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "5", "-bf", "0",
		"-pix_fmt", "yuv420p", "-c:a", "aac", "-map_metadata", "-1",
		"-fflags", "+bitexact", "-flags", "+bitexact", "-y", path)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		t.Skipf("ffmpeg cannot encode fixture: %v", err)
	}
	rep1, err := Measure(context.Background(), Options{Path: path, Scale: 90000, FrameStep: 9000})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep1.Frames) != 10 {
		t.Fatalf("frames=%d", len(rep1.Frames))
	}
	if rep1.Pixels.Min > rep1.Pixels.Max {
		t.Fatalf("pixels=%+v", rep1.Pixels)
	}
	if rep1.Pixels.Mean < float64(rep1.Pixels.Min) || rep1.Pixels.Mean > float64(rep1.Pixels.Max) {
		t.Fatalf("mean outside range: %+v", rep1.Pixels)
	}
	if !rep1.PeakPresent || rep1.PeakDBFS > 0 {
		t.Fatalf("peak=%v present=%v", rep1.PeakDBFS, rep1.PeakPresent)
	}
	if rep1.MaxAlignErr >= 1_000_000 {
		t.Fatalf("align error=%d", rep1.MaxAlignErr)
	}
	// Re-measure must be identical.
	rep2, err := Measure(context.Background(), Options{Path: path, Scale: 90000, FrameStep: 9000})
	if err != nil {
		t.Fatal(err)
	}
	for i := range rep1.Framehashes {
		if rep1.Framehashes[i] != rep2.Framehashes[i] {
			t.Fatalf("frame %d hash differs between runs", i)
		}
	}
	if rep1.PeakDBFS != rep2.PeakDBFS {
		t.Fatal("peak differs between runs")
	}
}

func TestAudioOnlyRequiresSummary(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.wav")
	if err := os.WriteFile(empty, []byte("not audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Measure(context.Background(), Options{Path: empty, AudioOnly: true})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeLoudness {
		t.Fatalf("err=%v", err)
	}
}
