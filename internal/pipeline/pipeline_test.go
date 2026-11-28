package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"archivectl/internal/clock"
	"archivectl/internal/fixture"
)

func writeFixtures(t *testing.T, dir string) (video, srt, vtt, rtpPath string) {
	t.Helper()
	video = filepath.Join(dir, "episode.mp4")
	if err := fixture.WriteMP4(video, fixture.VideoSpec{
		Width: 640, Height: 360, FPS: clock.Rate25, Frames: 50, Timescale: 25000, SampleSize: 400,
	}); err != nil {
		t.Fatal(err)
	}
	srt = filepath.Join(dir, "episode.srt")
	srtBody := "1\n00:00:00,500 --> 00:00:01,500\nHello\n\n2\n00:00:01,600 --> 00:00:02,000\nWorld\n"
	if err := os.WriteFile(srt, []byte(srtBody), 0o644); err != nil {
		t.Fatal(err)
	}
	vtt = filepath.Join(dir, "episode.vtt")
	vttBody := "WEBVTT\n\n00:00.500 --> 00:01.500 align:start\nHello\n\n00:01.600 --> 00:02.000\nWorld\n"
	if err := os.WriteFile(vtt, []byte(vttBody), 0o644); err != nil {
		t.Fatal(err)
	}
	rtpPath = filepath.Join(dir, "episode.rtp")
	blobs := fixture.RTPPackets(30, 90000, 3000)
	if err := os.WriteFile(rtpPath, fixture.PackRTP(blobs), 0o644); err != nil {
		t.Fatal(err)
	}
	return
}

func baseOptions(dir, video, srt, vtt, rtpPath string) Options {
	return Options{
		WorkDir: filepath.Join(dir, "work"),
		RunID:   "test",
		Case:    "unit",
		Inputs: []Input{
			{Path: video, Role: RoleVideo, Program: "ep"},
			{Path: srt, Role: RoleSubtitle, Program: "ep"},
			{Path: vtt, Role: RoleSubtitle, Program: "ep"},
			{Path: rtpPath, Role: RoleRTP, Program: "ep"},
		},
	}
}

func TestPipelineFirstRunAndRerunStable(t *testing.T) {
	dir := t.TempDir()
	video, srt, vtt, rtpPath := writeFixtures(t, dir)
	opts := baseOptions(dir, video, srt, vtt, rtpPath)

	run1, err := runOnce(opts)
	if err != nil {
		t.Fatal(err)
	}
	if run1.ExitCode != ExitOK {
		t.Fatalf("exit=%d errors=%+v", run1.ExitCode, run1.Manifest.Errors)
	}
	if !run1.Manifest.Metrics.BitrateOK || !run1.Manifest.Metrics.PSNROK || !run1.Manifest.Metrics.AlignmentOK {
		t.Fatalf("metrics not OK: %+v", run1.Manifest.Metrics)
	}
	if run1.Digest == "" {
		t.Fatal("digest empty")
	}

	run2, err := runOnce(opts)
	if err != nil {
		t.Fatal(err)
	}
	if run2.ExitCode != ExitOK {
		t.Fatalf("rerun exit=%d", run2.ExitCode)
	}
	if run2.Digest != run1.Digest {
		t.Fatalf("rerun digest changed: %s vs %s", run1.Digest, run2.Digest)
	}
	if !run2.SameDigest {
		t.Fatal("rerun should report same digest")
	}
}

func runOnce(opts Options) (*Run, error) {
	e, err := New(opts)
	if err != nil {
		return nil, err
	}
	return e.Run()
}
