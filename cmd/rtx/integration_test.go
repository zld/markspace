package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zld/rtx/internal/fixture"
	"github.com/zld/rtx/internal/index"
)

// setup writes the fixture set and returns (root, fixtures dir, out dir).
func setup(t *testing.T) (string, string, string) {
	t.Helper()
	root := t.TempDir()
	fix := filepath.Join(root, "fixtures")
	if code, out := runCmd(t, "fixture", "--out", fix); code != ExitOK {
		t.Fatalf("fixture: %s", out)
	}
	return root, fix, filepath.Join(root, "out")
}

func runFixture(t *testing.T, fix, out, name string) (int, string) {
	t.Helper()
	return runCmd(t, "run", "--input", filepath.Join(fix, name),
		"--target-bps", "64000", "--budget-ms", "5000", "--out", out)
}

func TestIntegrationReuseAndRecompute(t *testing.T) {
	_, fix, out := setup(t)

	if code, o := runFixture(t, fix, out, fixture.NormalName); code != ExitOK {
		t.Fatalf("normal run: %s", o)
	}
	// Remux: same content, new packaging -> re-parse then reuse.
	code, o := runFixture(t, fix, out, fixture.RemuxName)
	if code != ExitOK || !strings.Contains(o, `"action": "reuse"`) {
		t.Fatalf("remux should reuse: code=%d %s", code, o)
	}
	if !strings.Contains(o, `"layout_only"`) && !strings.Contains(o, "timing and sample mapping match") {
		t.Fatalf("remux reuse should record the re-parse reason: %s", o)
	}
	// Replaced: new content -> recompute.
	code, o = runFixture(t, fix, out, fixture.ReplacedName)
	if code != ExitOK || !strings.Contains(o, `"action": "recompute"`) {
		t.Fatalf("replaced should recompute: code=%d %s", code, o)
	}
	// Verify the replaced asset independently.
	code, o = runCmd(t, "verify", "--input", filepath.Join(fix, fixture.ReplacedName), "--out", out)
	if code != ExitOK || !strings.Contains(o, `"pass": true`) {
		t.Fatalf("replaced verify: code=%d %s", code, o)
	}
}

func TestIntegrationRepeatedRunIdentical(t *testing.T) {
	_, fix, out := setup(t)
	if code, o := runFixture(t, fix, out, fixture.NormalName); code != ExitOK {
		t.Fatalf("run: %s", o)
	}
	// Capture artifact digests from the summary JSON.
	first, _ := runFixture(t, fix, out, fixture.NormalName)
	_ = first
	// Locate the per-asset dir and hash the files.
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	var assetDirs []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			assetDirs = append(assetDirs, e.Name())
		}
	}
	if len(assetDirs) != 1 {
		t.Fatalf("expected one asset dir, got %v", assetDirs)
	}
	dir := filepath.Join(out, assetDirs[0])
	man1, _ := os.ReadFile(filepath.Join(dir, "manifest.json"))
	tr1, _ := os.ReadFile(filepath.Join(dir, "track-1.rtp"))

	code, o := runFixture(t, fix, out, fixture.NormalName)
	if code != ExitOK || !strings.Contains(o, `"reused_assets": 1`) {
		t.Fatalf("second run should report reuse: code=%d %s", code, o)
	}
	man2, _ := os.ReadFile(filepath.Join(dir, "manifest.json"))
	tr2, _ := os.ReadFile(filepath.Join(dir, "track-1.rtp"))
	if string(man1) != string(man2) || string(tr1) != string(tr2) {
		t.Fatal("repeated run changed artifact bytes")
	}
	// Removing the artifacts forces a recompute even though the index entry
	// exists, and the recomputed bytes must be identical.
	if err := os.Remove(filepath.Join(dir, "track-1.rtp")); err != nil {
		t.Fatal(err)
	}
	code, o = runFixture(t, fix, out, fixture.NormalName)
	if code != ExitOK || !strings.Contains(o, `"action": "recompute"`) {
		t.Fatalf("missing artifact should force recompute: code=%d %s", code, o)
	}
	tr3, _ := os.ReadFile(filepath.Join(dir, "track-1.rtp"))
	if string(tr1) != string(tr3) {
		t.Fatal("recomputed artifact differs from the original")
	}
}

func TestIntegrationFailuresNotIndexed(t *testing.T) {
	_, fix, out := setup(t)
	for _, name := range []string{fixture.BackwardName, fixture.TruncatedName} {
		code, o := runFixture(t, fix, out, name)
		if code != ExitInputFailed {
			t.Fatalf("%s: want exit %d, got %d: %s", name, ExitInputFailed, code, o)
		}
	}
	store, err := index.Open(filepath.Join(out, ".index"))
	if err != nil {
		t.Fatal(err)
	}
	if len(store.Entries) != 0 {
		t.Fatalf("failed assets were indexed: %+v", store.Entries)
	}
	entries, _ := os.ReadDir(out)
	for _, e := range entries {
		if e.IsDir() && e.Name() != ".index" {
			t.Fatalf("failed run left an asset dir: %s", e.Name())
		}
	}
}

func TestIntegrationWrapPassesAndVerifies(t *testing.T) {
	_, fix, out := setup(t)
	code, o := runFixture(t, fix, out, fixture.WrapName)
	if code != ExitOK {
		t.Fatalf("wrap run: code=%d %s", code, o)
	}
	code, o = runCmd(t, "verify", "--input", filepath.Join(fix, fixture.WrapName), "--out", out)
	if code != ExitOK {
		t.Fatalf("wrap verify: code=%d %s", code, o)
	}
	for _, want := range []string{`"payload_retention_pct": 100`, `"manifest_max_error_ns": 0`, `"pass": true`} {
		if !strings.Contains(o, want) {
			t.Fatalf("verify output missing %s: %s", want, o)
		}
	}
}

func TestIntegrationVerifyWrongSource(t *testing.T) {
	_, fix, out := setup(t)
	runFixture(t, fix, out, fixture.NormalName)
	code, o := runCmd(t, "verify", "--input", filepath.Join(fix, fixture.ReplacedName), "--out", out)
	if code != ExitInputFailed {
		t.Fatalf("verify with wrong source should fail: code=%d %s", code, o)
	}
}
