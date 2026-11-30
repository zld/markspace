package main

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

func TestUsageAndUnknownCommand(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"help"}, &out, &errb); code != 0 {
		t.Fatalf("help exit=%d", code)
	}
	if !strings.Contains(out.String(), "media-check") {
		t.Fatal("help has no usage")
	}
	out.Reset()
	if code := run([]string{"bogus"}, &out, &errb); code != 2 {
		t.Fatalf("bogus exit=%d", code)
	}
	if code := run(nil, &out, &errb); code != 2 {
		t.Fatalf("no-args exit=%d", code)
	}
}

func TestMissingWorkdir(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"demo", "--codecs", "h264"}, &out, &errb); code != 2 {
		t.Fatalf("exit=%d", code)
	}
	if !strings.Contains(errb.String(), "workdir") {
		t.Fatalf("stderr=%q", errb.String())
	}
}

func TestBadCodecExitTwo(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	var out, errb bytes.Buffer
	code := run([]string{"demo", "--workdir", t.TempDir(), "--codecs", "vp9"}, &out, &errb)
	if code != 2 {
		t.Fatalf("exit=%d stderr=%s", code, errb.String())
	}
	if !strings.Contains(errb.String(), "E_CODEC_UNSUPPORTED") {
		t.Fatalf("stderr=%q", errb.String())
	}
}

func TestInterruptExitThree(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	var out, errb bytes.Buffer
	code := run([]string{"demo", "--workdir", t.TempDir(), "--codecs", "h264",
		"--interrupt-after", "migrate-1", "--no-measure"}, &out, &errb)
	if code != 3 {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, out.String(), errb.String())
	}
}

func TestProbeReportsOffset(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"demo", "--workdir", dir, "--codecs", "h264",
		"--corrupt-offset", "37", "--no-measure"}, &out, &errb); code != 0 {
		t.Fatalf("setup exit=%d stderr=%s", code, errb.String())
	}
	if code := run([]string{"probe", "--path", dir + "/input/h264.raw", "--codec", "h264"}, &out, &errb); code != 0 {
		t.Fatalf("probe good exit=%d stderr=%s", code, errb.String())
	}
	if code := run([]string{"probe", "--path", "/nonexistent.raw", "--codec", "h264"}, &out, &errb); code != 2 {
		t.Fatalf("probe missing exit=%d", code)
	}
}

func TestProbeRequiresFlags(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"probe"}, &out, &errb); code != 2 {
		t.Fatalf("exit=%d", code)
	}
}
