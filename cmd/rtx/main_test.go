package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zld/rtx/internal/clock"
	"github.com/zld/rtx/internal/fixture"
)

// runCmd drives the CLI in-process and captures exit codes.
func runCmd(t *testing.T, args ...string) (int, string) {
	t.Helper()
	tmp := t.TempDir()
	oldStdout, oldStderr := os.Stdout, os.Stderr
	rf, _ := os.Create(filepath.Join(tmp, "stdout"))
	ef, _ := os.Create(filepath.Join(tmp, "stderr"))
	os.Stdout, os.Stderr = rf, ef
	code := run(args)
	rf.Close()
	ef.Close()
	os.Stdout, os.Stderr = oldStdout, oldStderr
	out, _ := os.ReadFile(rf.Name())
	errOut, _ := os.ReadFile(ef.Name())
	return code, string(out) + string(errOut)
}

func TestCLIUnknownCommand(t *testing.T) {
	if code, _ := runCmd(t, "bogus"); code != ExitBudget {
		t.Fatalf("want %d, got %d", ExitBudget, code)
	}
}

func TestCLIInvalidBudget(t *testing.T) {
	dir := t.TempDir()
	if code, _ := runCmd(t, "run", "--input", "x", "--target-bps", "64000",
		"--budget-ms", "5000", "--out", dir, "--concurrency", "999"); code != ExitBudget {
		t.Fatalf("want %d, got %d", ExitBudget, code)
	}
}

func TestCLIFixtureAndRun(t *testing.T) {
	root := t.TempDir()
	fix := filepath.Join(root, "fixtures")
	if code, out := runCmd(t, "fixture", "--out", fix); code != ExitOK {
		t.Fatalf("fixture: code=%d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(fix, fixture.NormalName)); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(root, "out")
	args := []string{"run", "--input", filepath.Join(fix, fixture.NormalName),
		"--target-bps", "64000", "--budget-ms", "5000", "--out", outDir}
	code, out := runCmd(t, args...)
	if code != ExitOK {
		t.Fatalf("run: code=%d %s", code, out)
	}
	var rep struct {
		Action string `json:"action"`
		Target int64  `json:"target_bps"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("output not JSON: %s", out)
	}
	if rep.Action != "recompute" || rep.Target != 64000 {
		t.Fatalf("unexpected summary %+v", rep)
	}
	// Second run reuses.
	code, out = runCmd(t, args...)
	if code != ExitOK || !strings.Contains(out, `"action": "reuse"`) {
		t.Fatalf("second run: code=%d %s", code, out)
	}
	code, out = runCmd(t, "verify", "--input", filepath.Join(fix, fixture.NormalName), "--out", outDir)
	if code != ExitOK {
		t.Fatalf("verify: code=%d %s", code, out)
	}
}

func TestCLIBackwardExitCode(t *testing.T) {
	root := t.TempDir()
	fix := filepath.Join(root, "fixtures")
	if code, _ := runCmd(t, "fixture", "--out", fix); code != ExitOK {
		t.Fatal("fixture setup failed")
	}
	code, out := runCmd(t, "run", "--input", filepath.Join(fix, fixture.BackwardName),
		"--target-bps", "64000", "--budget-ms", "5000", "--out", filepath.Join(root, "o"))
	if code != ExitInputFailed {
		t.Fatalf("want %d, got %d: %s", ExitInputFailed, code, out)
	}
	if !strings.Contains(out, "backward") || !strings.Contains(out, "track=1") {
		t.Fatalf("error should locate the backward sample: %s", out)
	}
}

func TestCLITruncatedExitCode(t *testing.T) {
	root := t.TempDir()
	fix := filepath.Join(root, "fixtures")
	runCmd(t, "fixture", "--out", fix)
	code, out := runCmd(t, "run", "--input", filepath.Join(fix, fixture.TruncatedName),
		"--target-bps", "64000", "--budget-ms", "5000", "--out", filepath.Join(root, "o"))
	if code != ExitInputFailed {
		t.Fatalf("want %d, got %d: %s", ExitInputFailed, code, out)
	}
}

func TestClassifyExit(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{clock.NewError(clock.ErrLimit, 0, 0, 0, "x"), ExitBudget},
		{clock.NewError(clock.ErrVerify, 0, 0, 0, "x"), ExitInputFailed},
		{clock.NewError(clock.ErrBackward, 0, 0, 0, "x"), ExitInputFailed},
		{clock.NewError(clock.ErrTruncated, 0, 0, 0, "x"), ExitInputFailed},
		{os.ErrNotExist, ExitInputFailed},
	}
	for _, c := range cases {
		if got := classifyExit(c.err); got != c.want {
			t.Fatalf("%v: want %d got %d", c.err, c.want, got)
		}
	}
}

var _ = context.Background
