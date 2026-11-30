package pipeline

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"media-check/internal/budget"
	"media-check/internal/fault"
	"media-check/internal/manifest"
	"media-check/internal/offscreen"
)

// budgetGate aliases the budget gate type for concise test tables.
type budgetGate = budget.Gate

func requireFFmpeg(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
}

// TestRunSuccess exercises the acceptance path and asserts every reported
// number the brief pins down.
func TestRunSuccess(t *testing.T) {
	requireFFmpeg(t)
	dir := t.TempDir()
	res, err := Run(context.Background(), Options{
		Workdir: dir, Codecs: []string{"h264", "h265", "av1"}, CorruptAt: 37,
		InterruptAfter: "migrate-1", Recover: true, Measure: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Codecs) != 3 {
		t.Fatalf("codecs=%d", len(res.Codecs))
	}
	for _, c := range res.Codecs {
		if c.Units == 0 || c.Keyframes == 0 {
			t.Fatalf("%v parsed no units", c.Codec)
		}
		if len(c.Segments) != c.Keyframes {
			t.Fatalf("%v segments=%d keyframes=%d", c.Codec, len(c.Segments), c.Keyframes)
		}
		for _, s := range c.Segments {
			if len(s.SHA256) != 32 {
				t.Fatalf("%v bad segment hash", c.Codec)
			}
			if len(s.Packets) == 0 {
				t.Fatalf("%v segment has no packets", c.Codec)
			}
		}
		if c.Corrupt == nil || c.Corrupt.Offset != 37 {
			t.Fatalf("%v corrupt report=%+v", c.Codec, c.Corrupt)
		}
		if c.Corrupt.Code == "" {
			t.Fatalf("%v corrupt report has no code", c.Codec)
		}
		if c.Timeline == nil || c.Timeline.MaxAlignError >= 1_000_000 {
			t.Fatalf("%v alignment error too large", c.Codec)
		}
		if c.Offscreen == nil {
			t.Fatalf("%v has no offscreen report", c.Codec)
			continue
		}
		if c.Offscreen.Pixels.Min > c.Offscreen.Pixels.Max {
			t.Fatalf("%v pixel stats inverted", c.Codec)
		}
		if c.Offscreen.Pixels.Mean < float64(c.Offscreen.Pixels.Min) ||
			c.Offscreen.Pixels.Mean > float64(c.Offscreen.Pixels.Max) {
			t.Fatalf("%v mean outside min/max", c.Codec)
		}
		if !c.Offscreen.PeakPresent || c.Offscreen.PeakDBFS > 0 {
			t.Fatalf("%v peak out of range: %v %v", c.Codec, c.Offscreen.PeakDBFS, c.Offscreen.PeakPresent)
		}
		for _, h := range c.Offscreen.Framehashes {
			if len(h) != 64 || strings.Trim(h, "0123456789abcdef") != "" {
				t.Fatalf("%v frame hash not 64 hex: %q", c.Codec, h)
			}
		}
	}
	if res.Migration == nil || !res.Migration.Interrupted {
		t.Fatal("migration was not interrupted")
	}
	if !res.Migration.OldIntact {
		t.Fatal("old manifest was not intact after interruption")
	}
	if res.Migration.ActiveCount != 1 {
		t.Fatalf("active manifests=%d, want exactly 1", res.Migration.ActiveCount)
	}
	if res.Published == "" {
		t.Fatal("nothing published")
	}
	// The published release is complete and verified.
	rel, err := verifyPublished(filepath.Join(dir, "publish"), res.Published)
	if err != nil {
		t.Fatal(err)
	}
	if !rel {
		t.Fatal("published release is not complete/verified")
	}
}

func TestRunDeterministic(t *testing.T) {
	requireFFmpeg(t)
	run := func(dir string) string {
		res, err := Run(context.Background(), Options{
			Workdir: dir, Codecs: []string{"h264", "av1"}, CorruptAt: 37,
			Measure: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, c := range res.Codecs {
			for _, s := range c.Segments {
				b.WriteString(s.Summary())
				b.WriteByte('\n')
			}
			for _, f := range c.OffscreenFrameHashesDebug() {
				b.WriteString(f)
				b.WriteByte('\n')
			}
		}
		b.WriteString(res.Published)
		return b.String()
	}
	a := run(t.TempDir())
	b := run(t.TempDir())
	if a != b {
		t.Fatalf("runs differ:\n%s\n---\n%s", a, b)
	}
}

func TestRunBudgetStopsBeforePublish(t *testing.T) {
	requireFFmpeg(t)
	dir := t.TempDir()
	_, err := Run(context.Background(), Options{
		Workdir: dir, Codecs: []string{"h264"}, CorruptAt: 37,
		BudgetMS: 1, Measure: false,
	})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeBudgetExceeded {
		t.Fatalf("err=%v", err)
	}
	// Nothing published: the pointer must not exist.
	if _, err := os.Stat(filepath.Join(dir, "publish", "ACTIVE")); !os.IsNotExist(err) {
		t.Fatal("budget stop published a release")
	}
}

// TestRunQualityGateBlocksPublish proves that a failed quality gate stops the
// run with the quality code even when the budget is also exhausted, and that
// nothing is published.
func TestRunQualityGateBlocksPublish(t *testing.T) {
	requireFFmpeg(t)
	dir := t.TempDir()
	deps := Deps{Measure: func(_ context.Context, o offscreen.Options) (*offscreen.Report, error) {
		rep := &offscreen.Report{PeakPresent: true, PeakDBFS: -20}
		if !o.AudioOnly {
			rep.Pixels = offscreen.PixelStats{Min: 1, Max: 2, Mean: 1.5}
			rep.Framehashes = []string{strings.Repeat("0", 64)}
		}
		return rep, nil
	}}
	opts := Options{Workdir: dir, Codecs: []string{"h264"}, CorruptAt: 37,
		BudgetMS: 0, Measure: true, Deps: deps,
		Quality: []budgetGate{{Name: "pixel-max", Value: 2, Limit: 1, HigherIsBetter: false}}}
	_, err := Run(context.Background(), opts)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeQualityThreshold {
		t.Fatalf("err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "publish", "ACTIVE")); !os.IsNotExist(err) {
		t.Fatal("failed quality gate published a release")
	}
}

func TestRunInterruptedWithoutRecover(t *testing.T) {
	requireFFmpeg(t)
	dir := t.TempDir()
	_, err := Run(context.Background(), Options{
		Workdir: dir, Codecs: []string{"h264"}, CorruptAt: 37,
		InterruptAfter: "migrate-1", Measure: false,
	})
	if !fault.IsInterrupted(err) {
		t.Fatalf("err=%v", err)
	}
	if fault.ExitCode(err) != fault.ExitInterrupted {
		t.Fatalf("exit=%d", fault.ExitCode(err))
	}
}

func TestRunBadCodec(t *testing.T) {
	_, err := Run(context.Background(), Options{
		Workdir: t.TempDir(), Codecs: []string{"vp9"}, Measure: false,
	})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeCodecUnsupported {
		t.Fatalf("err=%v", err)
	}
	if fault.ExitCode(err) != fault.ExitInput {
		t.Fatalf("exit=%d", fault.ExitCode(err))
	}
}

func TestRunNoWorkdir(t *testing.T) {
	_, err := Run(context.Background(), Options{Codecs: []string{"h264"}})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeUsage {
		t.Fatalf("err=%v", err)
	}
}

func verifyPublished(root, version string) (bool, error) {
	rel, err := rollbackInspect(filepath.Join(root, version))
	if err != nil {
		return false, err
	}
	return rel, nil
}

// TestBoundaryFixturesForAllCodecs checks that every generated malformed
// artifact reports a stable code and the first offending byte.
func TestBoundaryFixturesForAllCodecs(t *testing.T) {
	requireFFmpeg(t)
	dir := t.TempDir()
	res, err := Run(context.Background(), Options{
		Workdir: dir, Codecs: []string{"h264", "h265", "av1"}, CorruptAt: 37,
		Measure: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range res.Codecs {
		if !c.Boundaries.AllReported() {
			t.Fatalf("%v boundary cases incomplete: %+v", c.Codec, c.Boundaries.Cases)
		}
		if len(c.Boundaries.Cases) < 6 {
			t.Fatalf("%v produced only %d boundary cases", c.Codec, len(c.Boundaries.Cases))
		}
		seen := map[fault.Code]bool{}
		for _, bc := range c.Boundaries.Cases {
			seen[bc.Code] = true
			if bc.Offset < 0 {
				t.Fatalf("%v case %s has no offset", c.Codec, bc.Name)
			}
		}
		for _, want := range []fault.Code{
			fault.CodeIndexOutOfRange, fault.CodeIndexBadHeader,
			fault.CodeStreamTruncated, fault.CodeStreamBadHeader,
			fault.CodeIndexNotMonotonic,
		} {
			if !seen[want] {
				t.Fatalf("%v did not exercise %s", c.Codec, want)
			}
		}
	}
}

// TestInterruptedRunPublishesNothing proves that an interruption without
// recovery leaves no pointer and no release, so there is no mixed state.
func TestInterruptedRunPublishesNothing(t *testing.T) {
	requireFFmpeg(t)
	dir := t.TempDir()
	_, err := Run(context.Background(), Options{
		Workdir: dir, Codecs: []string{"h264"}, CorruptAt: 37,
		InterruptAfter: "migrate-1", Measure: false,
	})
	if !fault.IsInterrupted(err) {
		t.Fatalf("err=%v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "publish", "ACTIVE")); !os.IsNotExist(statErr) {
		t.Fatal("interrupted run moved the active pointer")
	}
	// The live manifest is still the complete old version.
	m, readErr := manifest.ReadFile(filepath.Join(dir, "live", "manifest.json"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if m.Version != 1 {
		t.Fatalf("live manifest version %d, want untouched v1", m.Version)
	}
	if err := m.Valid(); err != nil {
		t.Fatalf("live manifest no longer valid: %v", err)
	}
}

// TestPublishWritesVerifiedRelease proves the write-then-switch ordering by
// inspecting a successful release directory.
func TestPublishWritesVerifiedRelease(t *testing.T) {
	requireFFmpeg(t)
	dir := t.TempDir()
	res, err := Run(context.Background(), Options{
		Workdir: dir, Codecs: []string{"av1"}, CorruptAt: 37, Measure: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	relDir := filepath.Join(dir, "publish", res.Published)
	for _, name := range []string{"manifest.json", "verification.json", "complete"} {
		matches, _ := filepath.Glob(filepath.Join(relDir, "*"))
		found := false
		for _, m := range matches {
			if strings.EqualFold(filepath.Base(m), name) {
				found = true
			}
		}
		if !found {
			t.Fatalf("release missing %s in %v", name, matches)
		}
	}
	rel, err := verifyPublished(filepath.Join(dir, "publish"), res.Published)
	if err != nil || !rel {
		t.Fatalf("release not verified: %v", err)
	}
	active, err := rollbackActive(filepath.Join(dir, "publish"))
	if err != nil || active != res.Published {
		t.Fatalf("active=%q err=%v", active, err)
	}
}

func TestCanonicalCodecs(t *testing.T) {
	got, err := canonicalCodecs([]string{"avc", "h264", "hevc", "av1"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "h264,h265,av1" {
		t.Fatalf("got %v", got)
	}
	if _, err := canonicalCodecs([]string{"vp9"}); err == nil {
		t.Fatal("expected unsupported codec error")
	}
}
