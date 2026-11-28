package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// captureRun executes run with its output redirected to a pipe.
func captureRun(t *testing.T, args ...string) (string, int) {
	t.Helper()
	dir := t.TempDir()
	stdoutPath := filepath.Join(dir, "stdout")
	stderrPath := filepath.Join(dir, "stderr")
	stdout, err := os.Create(stdoutPath)
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := os.Create(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	code := run(args, stdout, stderr)
	stdout.Close()
	stderr.Close()
	out, err := os.ReadFile(stdoutPath)
	if err != nil {
		t.Fatal(err)
	}
	er, err := os.ReadFile(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(out) + string(er), code
}

func TestVerifyAllExitsZeroAndPrintsRequiredFields(t *testing.T) {
	work := t.TempDir()
	out, code := captureRun(t, "verify", "--case", "all", "--workdir", work)
	if code != 0 {
		t.Fatalf("exit = %d\n%s", code, out)
	}
	for _, field := range []string{
		"source=", "track=", "sample=", "input_offset=", "output_offset=",
		"pts_raw=", "pts_fixed=", "byte_delta=", "first_error=", "sha256=",
	} {
		if !strings.Contains(out, field) {
			t.Fatalf("output is missing %q", field)
		}
	}
	for _, name := range []string{"normal", "damaged", "boundary", "recover"} {
		if !strings.Contains(out, "case="+name) {
			t.Fatalf("missing case %s", name)
		}
	}
	// Every reported digest must be 64 hex characters.
	digestRe := regexp.MustCompile(`(?m)^sha256=([0-9a-f]{64})$`)
	if len(digestRe.FindAllString(out, -1)) != 4 {
		t.Fatalf("expected four 64-hex case digests, got:\n%s", out)
	}
	runRe := regexp.MustCompile(`run_digest sha256=([0-9a-f]{64}) `)
	if !runRe.MatchString(out) {
		t.Fatalf("missing 64-hex run digest")
	}
}

func TestVerifyIsByteIdenticalAcrossRuns(t *testing.T) {
	work := t.TempDir()
	first, code := captureRun(t, "verify", "--case", "all", "--workdir", work)
	if code != 0 {
		t.Fatalf("first run exit = %d", code)
	}
	second, code := captureRun(t, "verify", "--case", "all", "--workdir", work)
	if code != 0 {
		t.Fatalf("second run exit = %d", code)
	}
	if first != second {
		t.Fatalf("two consecutive runs differ")
	}
	// The output must not embed the working directory.
	if strings.Contains(first, work) {
		t.Fatalf("stable output leaked the working directory")
	}
}

func TestUnrecoverableCaseExitsThree(t *testing.T) {
	out, code := captureRun(t, "verify", "--case", "unrecoverable", "--workdir", t.TempDir())
	if code != 3 {
		t.Fatalf("exit = %d, want 3\n%s", code, out)
	}
	if !strings.Contains(out, "first_blocked=") {
		t.Fatalf("unrecoverable case did not name a blocked node:\n%s", out)
	}
	if !strings.Contains(out, "reproduced=true") {
		t.Fatalf("unrecoverable case did not reproduce the failure")
	}
}

func TestUnknownCaseExitsTwo(t *testing.T) {
	out, code := captureRun(t, "verify", "--case", "nope")
	if code != 2 {
		t.Fatalf("exit = %d, want 2\n%s", code, out)
	}
}

func TestMissingCommandExitsTwo(t *testing.T) {
	_, code := captureRun(t)
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
}

func TestDigestOfRunIsDeterministic(t *testing.T) {
	names := []string{"a", "b"}
	digests := map[string]string{"a": strings.Repeat("1", 64), "b": strings.Repeat("2", 64)}
	first := digestOfRun(names, digests)
	second := digestOfRun(names, digests)
	if first != second || len(first) != 64 {
		t.Fatalf("run digest not stable: %s vs %s", first, second)
	}
	digests["b"] = strings.Repeat("3", 64)
	if digestOfRun(names, digests) == first {
		t.Fatal("run digest must depend on case digests")
	}
}
