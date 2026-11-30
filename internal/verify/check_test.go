package verify

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zld/rtx/internal/clock"
	"github.com/zld/rtx/internal/container"
	"github.com/zld/rtx/internal/fixture"
	"github.com/zld/rtx/internal/manifest"
	"github.com/zld/rtx/internal/planner"
	"github.com/zld/rtx/internal/worker"
)

type run struct {
	dir    string
	src    string
	target int64
}

func produce(t *testing.T, o fixture.Opts, target int64) run {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "in.mp4")
	if err := fixture.Write(src, o); err != nil {
		t.Fatal(err)
	}
	a, err := container.ReadFile(src, container.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	params := planner.Params{TargetBPS: target, BudgetMS: 5000, PayloadType: 96, SSRC: 42,
		ClockRate: 90000, PacketizeMS: 20, Concurrency: 2, MaxPacketLen: 1200}
	dir := filepath.Join(root, "out")
	res, err := worker.Run(context.Background(), dir, a, params)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(src)
	dg, err := container.Compute(a, raw)
	if err != nil {
		t.Fatal(err)
	}
	m := manifest.Build(src, int64(len(raw)), dg.Content, dg.Container, params.ParamsKey(), target, res)
	if _, err := manifest.Write(dir, m); err != nil {
		t.Fatal(err)
	}
	return run{dir: dir, src: src, target: target}
}

// normalOpts spans 0.5 s (15 samples at 3000 ticks) with 4000 payload bytes:
// 64 kbps payload. Each sample fits in one 1200-byte packet, so 4240 wire
// bytes give 67840 bps of effective trace bitrate.
func normalOpts() fixture.Opts {
	return fixture.Opts{Timescale: 90000, Duration: 3000, Count: 15, TotalPayloadBytes: 4000, FastStart: true}
}

func TestCheckNormalPasses(t *testing.T) {
	r := produce(t, normalOpts(), 70000)
	rep, err := Check(r.src, r.dir, r.target, 0, DefaultTolerances())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Pass {
		t.Fatalf("should pass: %v", rep.Failures)
	}
	if rep.PayloadRetentionPct != 100 {
		t.Fatalf("retention=%f", rep.PayloadRetentionPct)
	}
	if rep.ManifestMaxErrorNS != 0 {
		t.Fatalf("time error=%d", rep.ManifestMaxErrorNS)
	}
}

func TestCheckBitrateTolerance(t *testing.T) {
	r := produce(t, normalOpts(), 70000)
	// Claim an impossible target: actual is ~69k, so 5000 bps is wildly off.
	rep, err := Check(r.src, r.dir, 5000, 0, DefaultTolerances())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Pass {
		t.Fatal("should fail bitrate check")
	}
	joined := strings.Join(rep.Failures, "; ")
	if !strings.Contains(joined, "bitrate error") {
		t.Fatalf("missing bitrate failure: %s", joined)
	}
}

func TestCheckTamperedTraceFails(t *testing.T) {
	r := produce(t, normalOpts(), 70000)
	// Drop one payload byte from the trace: retention must fall below 100%.
	p := filepath.Join(r.dir, worker.TraceFileName(1))
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	// Find a payload byte and flip it (digest changes but framing intact).
	data[len(data)-1] ^= 0xff
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := Check(r.src, r.dir, r.target, 0, DefaultTolerances())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Pass {
		t.Fatal("tampered trace must fail verification")
	}
}

func TestCheckMissingTraceFails(t *testing.T) {
	r := produce(t, normalOpts(), 70000)
	if err := os.Remove(filepath.Join(r.dir, worker.TraceFileName(1))); err != nil {
		t.Fatal(err)
	}
	rep, err := Check(r.src, r.dir, r.target, 0, DefaultTolerances())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Pass {
		t.Fatal("missing trace must fail")
	}
}

func TestCheckMissingManifest(t *testing.T) {
	r := produce(t, normalOpts(), 70000)
	os.Remove(filepath.Join(r.dir, manifest.Name))
	_, err := Check(r.src, r.dir, r.target, 0, DefaultTolerances())
	if err == nil || !clock.HasKind(err, clock.ErrVerify) {
		t.Fatalf("expected verify error, got %v", err)
	}
}

func TestCheckContentMismatch(t *testing.T) {
	r := produce(t, normalOpts(), 70000)
	// Replace source with a different asset while keeping output.
	other := filepath.Join(filepath.Dir(r.src), "other.mp4")
	if err := fixture.Write(other, fixture.Opts{Timescale: 90000, Durations: []uint32{3000, 3000}, FastStart: true}); err != nil {
		t.Fatal(err)
	}
	_, err := Check(other, r.dir, r.target, 0, DefaultTolerances())
	if err == nil || !clock.HasKind(err, clock.ErrVerify) {
		t.Fatalf("expected content mismatch verify error, got %v", err)
	}
}

func TestCheckUnexpectedArtifactFails(t *testing.T) {
	r := produce(t, normalOpts(), 70000)
	if err := os.WriteFile(filepath.Join(r.dir, "stray.bin"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := Check(r.src, r.dir, r.target, 0, DefaultTolerances())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Pass {
		t.Fatal("stray artifact must fail verification")
	}
}

func TestReportJSONFields(t *testing.T) {
	r := produce(t, normalOpts(), 70000)
	rep, err := Check(r.src, r.dir, r.target, 3, DefaultTolerances())
	if err != nil {
		t.Fatal(err)
	}
	b, err := rep.JSON()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"target_bps", "actual_bps", "bitrate_error_pct",
		"payload_retention_pct", "manifest_max_error_ns", "reused_assets"} {
		if !strings.Contains(string(b), `"`+key+`"`) {
			t.Fatalf("report missing %s: %s", key, b)
		}
	}
}
