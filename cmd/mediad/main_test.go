package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunRejectsBadArguments(t *testing.T) {
	var out, errb bytes.Buffer
	cases := [][]string{
		{},
		{"bogus"},
		{"demo", "--loss", "-0.1"},
		{"demo", "--loss", "2"},
		{"demo", "--chunk-size", "0"},
		{"demo", "--stop-after-chunks", "-1"},
		{"demo", "extra"},
		{"check"},
	}
	for _, args := range cases {
		out.Reset()
		errb.Reset()
		if code := run(args, &out, &errb); code != 2 {
			t.Fatalf("args %v: exit %d, want 2 (%s)", args, code, errb.String())
		}
	}
}

func TestRunDemoEndToEndReportsRequiredFields(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	code := run([]string{"demo", "--seed", "7", "--loss", "0.04", "--chunk-size", "2", "--work", dir}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	text := out.String()
	for _, key := range []string{
		"av_sync_ms=", "loss_recovery_rate=", "latency_p95_ms=",
		"aligned_segments=", "index_reused=", "manifest_sha256=",
	} {
		if !strings.Contains(text, key) {
			t.Fatalf("report missing %q:\n%s", key, text)
		}
	}
	if strings.Contains(text, `"status": "stopped"`) {
		t.Fatal("unexpected stop")
	}
}

func TestRunDemoStopThenResumeMatchesContinuous(t *testing.T) {
	dir := t.TempDir()
	run1 := func(args ...string) (string, int) {
		var out, errb bytes.Buffer
		full := append([]string{"demo", "--seed", "7", "--loss", "0.04", "--chunk-size", "2", "--work", dir}, args...)
		code := run(full, &out, &errb)
		return out.String(), code
	}
	stopped, _ := run1("--stop-after-chunks", "2")
	if !strings.Contains(stopped, "status=stopped") {
		t.Fatalf("expected stop: %s", stopped)
	}
	resumed, code := run1()
	if code != 0 {
		t.Fatalf("resume exit %d", code)
	}
	if field(resumed, "index_reused") != "true" {
		t.Fatal("resumed run should reuse the index")
	}
	resumedDigest := field(resumed, "manifest_sha256")

	// Clear only the job state, not the inputs, and run straight through in
	// the same directory: the digest must match byte for byte.
	for _, d := range []string{"index", "checkpoint"} {
		if err := os.RemoveAll(filepath.Join(dir, d)); err != nil {
			t.Fatal(err)
		}
	}
	continuous, code := run1()
	if code != 0 {
		t.Fatalf("continuous exit %d", code)
	}
	if got := field(continuous, "manifest_sha256"); got != resumedDigest {
		t.Fatalf("resumed digest %s != continuous %s", resumedDigest, got)
	}
}

func TestRunDemoReplacedInputDoesNotReuseIndex(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"demo", "--work", dir}, &out, &errb); code != 0 {
		t.Fatalf("first run exit %d: %s", code, errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := run([]string{"demo", "--work", dir, "--replace-input"}, &out, &errb); code != 0 {
		t.Fatalf("replacement run exit %d: %s", code, errb.String())
	}
	if field(out.String(), "index_reused") != "false" {
		t.Fatalf("replaced input must not reuse index:\n%s", out.String())
	}
}

func TestRunCheckReportsCorruptInputWithSource(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"demo", "--work", dir}, &out, &errb); code != 0 {
		t.Fatalf("setup exit %d", code)
	}
	bad := filepath.Join(dir, "media", "corrupt-truncated.mp4")
	out.Reset()
	errb.Reset()
	code := run([]string{"check", bad}, &out, &errb)
	if code != 1 {
		t.Fatalf("corrupt input must exit 1, got %d", code)
	}
	text := out.String() + errb.String()
	if !strings.Contains(text, bad) || !strings.Contains(text, "rejected") {
		t.Fatalf("check output should name the file and refuse it:\n%s", text)
	}
	if !strings.Contains(text, "@") {
		t.Fatalf("check output should include a source offset:\n%s", text)
	}
}

func TestRunCheckAcceptsHealthyInput(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"demo", "--work", dir}, &out, &errb); code != 0 {
		t.Fatalf("setup exit %d", code)
	}
	good := filepath.Join(dir, "media", "r360.mp4")
	out.Reset()
	errb.Reset()
	if code := run([]string{"check", good}, &out, &errb); code != 0 {
		t.Fatalf("healthy input exit %d: %s", code, out.String()+errb.String())
	}
	if !strings.Contains(out.String(), "ok") {
		t.Fatalf("expected ok: %s", out.String())
	}
}

func TestRunVersion(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"version"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), "manifest schema") {
		t.Fatalf("version output: %s", out.String())
	}
}

// field extracts "key=value" from the report header lines.
func field(report, key string) string {
	for _, line := range strings.Split(report, "\n") {
		if strings.HasPrefix(line, key+"=") {
			return strings.TrimPrefix(line, key+"=")
		}
	}
	return ""
}

func TestMain(m *testing.M) {
	os.Exit(m.Run())
}
