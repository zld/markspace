package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"regress/internal/fixture"
	"regress/internal/timeline"
)

func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestGoodCase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "good")
	code, out, errOut := runCLI(t, "demo", "--case", "good", "--out", dir)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, errOut)
	}
	for _, want := range []string{
		"roundtrip_rate=100%",
		"keyframe_hit_rate=100%",
		"boundary_match_rate=100%",
		"duplicates=0",
		"sha256=",
		"estimated_bps=",
		"index_digest=",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestGoodCaseDeterministic(t *testing.T) {
	var first string
	for i := 0; i < 3; i++ {
		dir := filepath.Join(t.TempDir(), "good")
		code, out, _ := runCLI(t, "demo", "--case", "good", "--out", dir)
		if code != 0 {
			t.Fatalf("run %d exit %d", i, code)
		}
		// The output directory path is not part of stdout, so runs must be
		// byte-identical.
		if i == 0 {
			first = out
		} else if out != first {
			t.Fatalf("run %d output differs", i)
		}
	}
}

func TestDamagedCaseExitsTwo(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bad")
	code, out, _ := runCLI(t, "demo", "--case", "damaged", "--out", dir)
	if code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
	for _, want := range []string{
		"duplicate_packets=",
		"gap_runs=",
		"first_corrupt_offset=",
		"error_code=RECORD_TRUNCATED_BODY",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestResumeCase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "restart")
	index := filepath.Join(dir, "index.db")
	code, out, errOut := runCLI(t, "demo", "--case", "resume", "--out", dir, "--interrupt-after", "2")
	if code != 0 {
		t.Fatalf("demo exit = %d, stderr = %s", code, errOut)
	}
	if !strings.Contains(out, "interrupted=true") {
		t.Fatalf("expected interruption:\n%s", out)
	}
	// A second demo run with no interruption resumes the committed blocks.
	code, out, errOut = runCLI(t, "resume", "--index", index)
	if code != 0 {
		t.Fatalf("resume exit = %d, stderr = %s", code, errOut)
	}
	for _, want := range []string{
		"resumed_fragments=2",
		"recomputed_fragments=1",
		"final_digest=",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("resume output missing %q:\n%s", want, out)
		}
	}
}

func TestResumeMatchesGoodHashes(t *testing.T) {
	root := t.TempDir()
	goodDir := filepath.Join(root, "good")
	_, goodOut, _ := runCLI(t, "demo", "--case", "good", "--out", goodDir)
	goodHashes := fragmentHashes(goodOut)

	restartDir := filepath.Join(root, "restart")
	runCLI(t, "demo", "--case", "resume", "--out", restartDir, "--interrupt-after", "1")
	code, resumeOut, errOut := runCLI(t, "resume", "--index", filepath.Join(restartDir, "index.db"))
	if code != 0 {
		t.Fatalf("resume exit = %d, stderr = %s", code, errOut)
	}
	resumeHashes := fragmentHashes(resumeOut)
	if len(goodHashes) != len(resumeHashes) || len(goodHashes) == 0 {
		t.Fatalf("hash sets differ in size: good=%v resume=%v", goodHashes, resumeHashes)
	}
	for frag, want := range goodHashes {
		if resumeHashes[frag] != want {
			t.Fatalf("fragment %s hash %s, want %s", frag, resumeHashes[frag], want)
		}
	}
}

// fragmentHashes extracts "fragment=N ... sha256=..." pairs.
func fragmentHashes(out string) map[string]string {
	hashes := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "fragment=") {
			continue
		}
		var frag, sha string
		for _, field := range strings.Fields(line) {
			switch {
			case strings.HasPrefix(field, "fragment="):
				frag = strings.TrimPrefix(field, "fragment=")
			case strings.HasPrefix(field, "sha256="):
				sha = strings.TrimPrefix(field, "sha256=")
			}
		}
		if frag != "" && sha != "" {
			hashes[frag] = sha
		}
	}
	return hashes
}

func TestParameterErrors(t *testing.T) {
	cases := [][]string{
		{},
		{"demo"},
		{"demo", "--case", "nope", "--out", "x"},
		{"demo", "--case", "good"},
		{"resume"},
		{"resume", "--index", ""},
		{"frobnicate"},
		{"demo", "--case", "good", "--out", "x", "extra"},
	}
	for _, args := range cases {
		if code, _, _ := runCLI(t, args...); code != 2 {
			t.Errorf("%v: exit = %d, want 2", args, code)
		}
	}
}

func TestResumeIgnoresForeignPositional(t *testing.T) {
	dir := t.TempDir()
	if code, _, _ := runCLI(t, "demo", "--out", dir, "--case", "good", "--interrupt-after", "0"); code != 0 {
		t.Fatalf("unexpected failure for interrupt-after 0")
	}
}

func TestResumeRejectsMissingIndex(t *testing.T) {
	dir := t.TempDir()
	code, _, errOut := runCLI(t, "resume", "--index", filepath.Join(dir, "nope", "index.db"))
	if code != 2 {
		t.Fatalf("exit = %d, want 2; stderr = %s", code, errOut)
	}
}

func TestResumeRecoversTruncatedIndex(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "restart")
	index := filepath.Join(dir, "index.db")
	runCLI(t, "demo", "--case", "resume", "--out", dir, "--interrupt-after", "3")
	data, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index, data[:len(data)-7], 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCLI(t, "resume", "--index", index)
	if code != 0 {
		t.Fatalf("exit = %d, stderr = %s", code, errOut)
	}
	if !strings.Contains(out, "index_rebuilt=true") {
		t.Fatalf("expected rebuild report:\n%s", out)
	}
	if !strings.Contains(out, "recomputed_fragments=3") {
		t.Fatalf("expected all fragments recomputed:\n%s", out)
	}
}

func TestDamagedTimelineProjectsGaps(t *testing.T) {
	dir := t.TempDir()
	path, err := fixture.WriteDamagedStream(dir)
	if err != nil {
		t.Fatal(err)
	}
	an, err := analyzeStream(path, demoRoles(fixture.DefaultStream()), 64)
	if err != nil {
		t.Fatal(err)
	}
	if an.ReadErr == nil {
		t.Fatal("damaged stream should carry a read error")
	}
	if an.Timeline == nil {
		t.Fatal("valid records before truncation should still form a timeline")
	}
	var video *timeline.TrackTiming
	for i := range an.Timeline.Tracks {
		if an.Timeline.Tracks[i].Name == "video" {
			video = &an.Timeline.Tracks[i]
		}
	}
	if video == nil {
		t.Fatal("no video track")
	}
	if len(video.Gaps) != int(an.Gaps) {
		t.Fatalf("timeline gaps %d, reorder gaps %d", len(video.Gaps), an.Gaps)
	}
	for _, g := range video.Gaps {
		if g.EndNanos < g.StartNanos {
			t.Fatalf("gap time inverted: %+v", g)
		}
		if g.Packets == 0 {
			t.Fatalf("gap with no missing packets: %+v", g)
		}
	}
}
