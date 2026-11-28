package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"mediasync/internal/demo"
)

func TestDemoCommandExitCodes(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want int
	}{
		{"clean", []string{"demo", "--seed", "17", "--work", t.TempDir()}, 0},
		{"corrupt", []string{"demo", "--seed", "17", "--corrupt", "truncate,index-duplicate,subtitle-offset", "--work", t.TempDir()}, 2},
		{"bad corruption", []string{"demo", "--seed", "17", "--corrupt", "nonsense", "--work", t.TempDir()}, 3},
		{"missing work", []string{"demo", "--seed", "17"}, 3},
		{"unknown command", []string{"bogus"}, 3},
		{"help", []string{"help"}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			if got := run(tc.args, &out, &errb); got != tc.want {
				t.Fatalf("exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", got, tc.want, out.String(), errb.String())
			}
		})
	}
}

func TestCleanOutputContainsRequiredFigures(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"demo", "--seed", "17", "--work", t.TempDir()}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	text := out.String()
	for _, want := range []string{"frames", "keyframes", "sha256", "pixel mean", "dBFS", "alignment error", "0 tic", "errors"} {
		if !strings.Contains(text, want) {
			t.Fatalf("output missing %q:\n%s", want, text)
		}
	}
}

func TestCorruptOutputNamesThreeDefects(t *testing.T) {
	var out, errb bytes.Buffer
	code := run([]string{"demo", "--seed", "17", "--corrupt", "truncate,index-duplicate,subtitle-offset", "--work", t.TempDir()}, &out, &errb)
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	text := out.String()
	for _, want := range []string{"truncated-segment", "bytes=[", "index-duplicate", "alignment-exceeds-tolerance", "ticks=["} {
		if !strings.Contains(text, want) {
			t.Fatalf("output missing %q:\n%s", want, text)
		}
	}
}

func TestJSONSummaryIsStable(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"demo", "--seed", "17", "--work", dir, "--json"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var sum demo.Summary
	if err := json.Unmarshal(out.Bytes(), &sum); err != nil {
		t.Fatalf("json: %v\n%s", err, out.String())
	}
	if sum.Frames != 48 || sum.Keyframes != 4 || len(sum.SHA256) != 64 {
		t.Fatalf("summary = %+v", sum)
	}
	if sum.AlignmentError > 1 {
		t.Fatalf("alignment error %d exceeds 1 tic", sum.AlignmentError)
	}
	if sum.Errors != 0 {
		t.Fatalf("errors = %d", sum.Errors)
	}
}

func TestCrashThenRerunRecovers(t *testing.T) {
	dir := t.TempDir()
	var out, errb bytes.Buffer
	if code := run([]string{"demo", "--seed", "17", "--crash", "after-artifact", "--work", dir}, &out, &errb); code != 3 {
		t.Fatalf("crash exit = %d, want 3\n%s", code, out.String())
	}
	out.Reset()
	errb.Reset()
	if code := run([]string{"demo", "--seed", "17", "--work", dir}, &out, &errb); code != 0 {
		t.Fatalf("recovery exit = %d, want 0\n%s\n%s", code, out.String(), errb.String())
	}
	text := out.String()
	if !strings.Contains(text, "republished=0") || !strings.Contains(text, "unrecorded=0") {
		t.Fatalf("recovery counters not zero:\n%s", text)
	}
	// Rerun once more: everything must be reused.
	out.Reset()
	if code := run([]string{"demo", "--seed", "17", "--work", dir}, &out, &errb); code != 0 {
		t.Fatalf("second rerun exit = %d\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "published=0") {
		t.Fatalf("second rerun republished:\n%s", out.String())
	}
}
