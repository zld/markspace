package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// buildLab compiles the CLI once for the end-to-end tests.
func buildLab(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "archive-lab")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, out)
	}
	return bin
}

func runCLI(t *testing.T, bin, workdir string, args ...string) (map[string]any, int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = workdir
	out, _ := cmd.CombinedOutput()
	code := cmd.ProcessState.ExitCode()
	report := map[string]any{}
	// Only success output is JSON; ignore decode errors for failure cases.
	_ = json.Unmarshal(out, &report)
	return report, code
}

func TestCLIEndToEnd(t *testing.T) {
	bin := buildLab(t)
	work := t.TempDir()
	casesDir := filepath.Join(work, "cases")
	stateDir := filepath.Join(work, "state")

	// fixture generation
	if _, code := runCLI(t, bin, work, "fixture", "--dir", casesDir); code != 0 {
		t.Fatalf("fixture exit %d", code)
	}

	quality := []string{
		"--state-dir", stateDir,
		"--target-bps", "800000", "--max-bps", "900000",
		"--min-psnr", "35", "--budget-ms", "5000",
	}

	// normal success: all acceptance fields present and within bounds.
	normal := filepath.Join(casesDir, "normal.m3u8")
	report, code := runCLI(t, bin, work, append([]string{"run", "--input", normal}, quality...)...)
	if code != 0 {
		t.Fatalf("normal run exit %d", code)
	}
	for _, field := range []string{
		"target_bps", "actual_bps", "bitrate_error_pct", "psnr_db",
		"playlist_drift_ms", "input_sha256", "config_sha256",
	} {
		if _, ok := report[field]; !ok {
			t.Fatalf("report missing field %q: %v", field, report)
		}
	}
	if errPct := report["bitrate_error_pct"].(float64); errPct > 5 || errPct < -5 {
		t.Fatalf("bitrate error out of bounds: %v", errPct)
	}
	if psnr := report["psnr_db"].(float64); psnr < 35 {
		t.Fatalf("psnr below threshold: %v", psnr)
	}
	if drift := report["playlist_drift_ms"].(float64); drift > 1.0 {
		t.Fatalf("drift exceeds 1ms: %v", drift)
	}

	// damaged inputs exit 2 with a location.
	for _, damaged := range []string{"truncated.m3u8", "malformed.mpd"} {
		_, code := runCLI(t, bin, work,
			append([]string{"run", "--input", filepath.Join(casesDir, damaged)}, quality...)...)
		if code != 2 {
			t.Fatalf("%s expected exit 2, got %d", damaged, code)
		}
	}

	// argument error exits 1.
	if _, code := runCLI(t, bin, work, "run", "--input", normal); code != 1 {
		t.Fatalf("arg error expected exit 1, got %d", code)
	}
}

func TestCLIRecoverySequence(t *testing.T) {
	bin := buildLab(t)
	work := t.TempDir()
	casesDir := filepath.Join(work, "cases")
	stateDir := filepath.Join(work, "state")
	if _, code := runCLI(t, bin, work, "fixture", "--dir", casesDir); code != 0 {
		t.Fatalf("fixture exit %d", code)
	}
	quality := []string{
		"--state-dir", stateDir,
		"--target-bps", "800000", "--max-bps", "900000",
		"--min-psnr", "35", "--budget-ms", "5000",
	}
	first, code := runCLI(t, bin, work,
		append([]string{"run", "--input", filepath.Join(casesDir, "normal.m3u8")}, quality...)...)
	if code != 0 {
		t.Fatalf("normal exit %d", code)
	}
	// replace and metadata rebuild with new digests and cache miss.
	for _, name := range []string{"replace.m3u8", "metadata.m3u8"} {
		r, code := runCLI(t, bin, work,
			append([]string{"run", "--input", filepath.Join(casesDir, name)}, quality...)...)
		if code != 0 || !r["index_rebuilt"].(bool) || r["cache"].(string) != "miss" {
			t.Fatalf("%s unexpected state: code=%d report=%v", name, code, r)
		}
		if r["input_sha256"] == first["input_sha256"] {
			t.Fatalf("%s must change input digest", name)
		}
	}
	// unchanged reuses the index and cache with an identical report digest.
	r, code := runCLI(t, bin, work,
		append([]string{"run", "--input", filepath.Join(casesDir, "unchanged.m3u8")}, quality...)...)
	if code != 0 {
		t.Fatalf("unchanged exit %d", code)
	}
	if r["index_rebuilt"].(bool) || r["cache"].(string) != "hit" {
		t.Fatalf("unchanged must reuse index and cache: %v", r)
	}
	if r["input_sha256"] != first["input_sha256"] ||
		r["report_sha256"] != first["report_sha256"] {
		t.Fatalf("unchanged digests must match normal: %v vs %v",
			r["report_sha256"], first["report_sha256"])
	}
	if !strings.HasPrefix(r["input_sha256"].(string), "0") &&
		len(r["input_sha256"].(string)) != 64 {
		t.Fatal("input digest format unexpected")
	}
}
