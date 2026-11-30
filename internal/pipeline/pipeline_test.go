package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"continuity/internal/fault"
	"continuity/internal/merge"
)

// fakeRenderer writes deterministic bytes and counts how often Adjust is
// invoked, so tests can assert cache reuse versus recomputation.
type fakeRenderer struct {
	calls    int32
	failOnce int32
}

func (f *fakeRenderer) Adjust(_ context.Context, input, output string, targetKbps int, _ string) (*RenderOutcome, error) {
	atomic.AddInt32(&f.calls, 1)
	if atomic.LoadInt32(&f.failOnce) == 1 {
		return nil, fault.New(fault.CodeTool, "injected render failure")
	}
	body := []byte("rendered:" + filepath.Base(input) + ":" + itoa(targetKbps))
	if err := os.WriteFile(output, body, 0o644); err != nil {
		return nil, err
	}
	return &RenderOutcome{
		Size:       int64(len(body)),
		DurationMs: 1000,
		ActualKbps: targetKbps,
	}, nil
}

func (f *fakeRenderer) PSNR(_ context.Context, _, _ string) (float64, error) {
	return 42.5, nil
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func baseCfg(in, out string) Config {
	return Config{
		InputDir: in, OutDir: out, TargetKbps: 800,
		Workers: 2, Overlap: merge.OverlapCrop, Codec: "h264",
	}
}

func TestRunIdempotentAndCachesReuse(t *testing.T) {
	in, out := t.TempDir(), t.TempDir()
	writeSegments(t, in)
	fr := &fakeRenderer{}

	m1, err := Run(context.Background(), baseCfg(in, out), fr)
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	firstCalls := atomic.LoadInt32(&fr.calls)
	if firstCalls != 2 || m1.Segments != 2 {
		t.Fatalf("want 2 renders, got calls=%d metrics=%+v", firstCalls, m1)
	}
	if m1.ManifestSHA256 == "" {
		t.Fatal("manifest hash required")
	}

	// Second run: identical inputs must reuse outputs and yield the same
	// manifest digest and output hashes.
	m2, err := Run(context.Background(), baseCfg(in, out), fr)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if m2.ManifestSHA256 != m1.ManifestSHA256 {
		t.Fatal("manifest digest must be stable across identical runs")
	}
	for name, h1 := range m1.OutputHashes {
		if m2.OutputHashes[name] != h1 {
			t.Fatalf("output hash for %s changed", name)
		}
	}
	if atomic.LoadInt32(&fr.calls) != firstCalls {
		t.Fatalf("identical rerun must not re-render: calls went %d->%d",
			firstCalls, atomic.LoadInt32(&fr.calls))
	}
	if m2.ReusedFromCache < 2 {
		t.Fatalf("second run should reuse cached outputs: %+v", m2)
	}
}

func TestCancellationStopsWorkers(t *testing.T) {
	in, out := t.TempDir(), t.TempDir()
	writeSegments(t, in)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // already canceled
	_, err := Run(ctx, baseCfg(in, out), &fakeRenderer{})
	if err == nil {
		t.Fatal("canceled run must return an error")
	}
}

func TestRenderFailureIsLocatedAndNoCommit(t *testing.T) {
	in, out := t.TempDir(), t.TempDir()
	writeSegments(t, in)
	fr := &fakeRenderer{failOnce: 1}
	_, err := Run(context.Background(), baseCfg(in, out), fr)
	if fault.CodeOf(err) != fault.CodeTool {
		t.Fatalf("want tool error, got %v", err)
	}
	// Staging must contain no leftover temp after the failed run.
	staging := filepath.Join(out, ".continuity", "store", "staging")
	if entries, _ := os.ReadDir(staging); len(entries) != 0 {
		t.Fatalf("failed render left temp artifacts: %v", entries)
	}
}

func TestInvalidConfigExitTwo(t *testing.T) {
	cfg := baseCfg(t.TempDir(), t.TempDir())
	cfg.TargetKbps = 0
	if _, err := Run(context.Background(), cfg, &fakeRenderer{});
		fault.CodeOf(err) != fault.CodeArg {
		t.Fatalf("want invalid_argument, got %v", err)
	}
	cfg2 := baseCfg(t.TempDir(), t.TempDir())
	cfg2.Workers = 999
	if _, err := Run(context.Background(), cfg2, &fakeRenderer{});
		fault.CodeOf(err) != fault.CodeLimit {
		t.Fatalf("want limit error, got %v", err)
	}
}
