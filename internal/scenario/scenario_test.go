package scenario

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mediasync/internal/clock"
	"mediasync/internal/fixture"
	"mediasync/internal/mp4"
	"mediasync/internal/mserr"
)

func TestDemoAcceptance(t *testing.T) {
	dir := t.TempDir()
	res, err := Demo(Options{Seed: 7, OutDir: dir})
	if err != nil {
		t.Fatalf("demo: %v", err)
	}
	if res.SyncErrorTic > 1 {
		t.Fatalf("sync_error_tic=%d exceeds 1", res.SyncErrorTic)
	}
	if res.LossRecoveryRate != 1.0 {
		t.Fatalf("loss_recovery_rate=%v want 1.0", res.LossRecoveryRate)
	}
	if len(res.Errors) != 0 {
		t.Fatalf("errors=%v", res.Errors)
	}
	if res.ManifestSHA256 == "" {
		t.Fatalf("empty manifest digest")
	}
	if res.Segments == 0 {
		t.Fatalf("no segments produced")
	}
	if res.RecoveredPackets != res.MissingPackets || res.MissingPackets == 0 {
		t.Fatalf("recovered=%d missing=%d", res.RecoveredPackets, res.MissingPackets)
	}
	// A manifest file must exist and match the reported digest.
	path := filepath.Join(dir, "align", "manifest.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	doc := digestBytes(data)
	if doc != res.ManifestSHA256 {
		t.Fatalf("manifest file digest %s != reported %s", doc, res.ManifestSHA256)
	}
}

// digestBytes returns the hex SHA-256 of data.
func digestBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestDemoResumeStable(t *testing.T) {
	dir := t.TempDir()
	first, err := Demo(Options{Seed: 7, OutDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	second, err := ResumeAlign(Options{Seed: 7, OutDir: AlignDir(dir)})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if first.ManifestSHA256 != second.ManifestSHA256 {
		t.Fatalf("digest changed on resume: %s vs %s", first.ManifestSHA256, second.ManifestSHA256)
	}
	if second.DuplicateSegments != 0 {
		t.Fatalf("duplicate segments on resume: %d", second.DuplicateSegments)
	}
}

func TestResumeDemoComplete(t *testing.T) {
	dir := t.TempDir()
	first, err := Demo(Options{Seed: 7, OutDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	second, err := ResumeDemo(Options{Seed: 7, OutDir: dir})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if second.ManifestSHA256 != first.ManifestSHA256 {
		t.Fatalf("digest changed: %s vs %s", first.ManifestSHA256, second.ManifestSHA256)
	}
	if second.DuplicateSegments != 0 {
		t.Fatalf("duplicate segments=%d", second.DuplicateSegments)
	}
	if second.LossRecoveryRate != 1.0 {
		t.Fatalf("resume loss rate=%v", second.LossRecoveryRate)
	}
	if second.ResumedSegments != first.Segments {
		t.Fatalf("resumed=%d want %d", second.ResumedSegments, first.Segments)
	}
}

func TestDemoJSONFields(t *testing.T) {
	res, err := Demo(Options{Seed: 7, OutDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		"sync_error_tic", "loss_recovery_rate", "p95_ms",
		"manifest_sha256", "recovered_packets", "errors",
	} {
		if _, ok := m[field]; !ok {
			t.Fatalf("missing JSON field %q", field)
		}
	}
}

func TestDemoDeterministicDigest(t *testing.T) {
	d1 := t.TempDir()
	d2 := t.TempDir()
	a, err := Demo(Options{Seed: 42, OutDir: d1})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Demo(Options{Seed: 42, OutDir: d2})
	if err != nil {
		t.Fatal(err)
	}
	if a.ManifestSHA256 != b.ManifestSHA256 {
		t.Fatalf("digest depends on output directory: %s vs %s", a.ManifestSHA256, b.ManifestSHA256)
	}
}

func TestScenarioNormal(t *testing.T) {
	res, err := Run(KindNormal, Options{Seed: 3, OutDir: t.TempDir()})
	if err != nil {
		t.Fatalf("normal: %v", err)
	}
	if res.SyncErrorTic > 1 || res.Segments == 0 || res.Cues == 0 {
		t.Fatalf("res=%+v", res)
	}
}

func TestScenarioLossRecoversAll(t *testing.T) {
	res, err := Run(KindLoss, Options{Seed: 3, OutDir: t.TempDir()})
	if err != nil {
		t.Fatalf("loss: %v", err)
	}
	if res.LossRecoveryRate != 1.0 || res.RecoveredPackets != res.MissingPackets {
		t.Fatalf("res=%+v", res)
	}
}

func TestScenarioDrift(t *testing.T) {
	res, err := Run(KindDrift, Options{Seed: 3, OutDir: t.TempDir()})
	if err != nil {
		t.Fatalf("drift: %v", err)
	}
	if res.DriftTicks == 0 {
		t.Fatalf("drift correction not recorded")
	}
	if res.SyncErrorTic > 1 {
		t.Fatalf("sync error %d", res.SyncErrorTic)
	}
}

func TestScenarioFailures(t *testing.T) {
	cases := []struct {
		kind Kind
		code mserr.Code
	}{
		{KindCorrupt, mserr.TruncatedInput},
		{KindOverlap, mserr.Overlap},
		{KindNoKeyframe, mserr.NoCommonKeyframe},
	}
	for _, c := range cases {
		res, err := Run(c.kind, Options{Seed: 3, OutDir: t.TempDir()})
		if err == nil {
			t.Fatalf("%s: expected error", c.kind)
		}
		if !mserr.HasCode(err, c.code) {
			t.Fatalf("%s: expected code %s, got %v", c.kind, c.code, err)
		}
		if len(res.Errors) == 0 {
			t.Fatalf("%s: no diagnostics", c.kind)
		}
		if res.Segments != 0 {
			t.Fatalf("%s: failure produced %d segments", c.kind, res.Segments)
		}
	}
}

func TestScenarioFailuresLocateInput(t *testing.T) {
	// Corrupt must locate a byte offset; overlap must locate a line.
	res, err := Run(KindCorrupt, Options{Seed: 3, OutDir: t.TempDir()})
	if err == nil {
		t.Fatal("expected error")
	}
	e, ok := mserr.From(err)
	if !ok || !e.HasByte {
		t.Fatalf("corrupt error lacks byte offset: %v", err)
	}
	_ = res
	res, err = Run(KindOverlap, Options{Seed: 3, OutDir: t.TempDir()})
	if err == nil {
		t.Fatal("expected error")
	}
	e, ok = mserr.From(err)
	if !ok || !e.HasLine {
		t.Fatalf("overlap error lacks line: %v", err)
	}
	_ = res
}

func TestParseKind(t *testing.T) {
	if _, err := ParseKind("nope"); !mserr.HasCode(err, mserr.Unsupported) {
		t.Fatalf("expected Unsupported, got %v", err)
	}
	k, err := ParseKind("loss")
	if err != nil || k != KindLoss {
		t.Fatalf("k=%v err=%v", k, err)
	}
}

func TestCrashAndResumeMatchesCleanDigest(t *testing.T) {
	cleanDir := t.TempDir()
	clean, err := Demo(Options{Seed: 7, OutDir: cleanDir})
	if err != nil {
		t.Fatal(err)
	}
	// A crashed alignment run commits only a prefix of segments.
	crashDir := t.TempDir()
	opts := Options{Seed: 7, OutDir: AlignDir(crashDir), CrashAfterSegments: 4}
	_, crashErr := Run(KindNormal, opts)
	if crashErr == nil {
		t.Fatalf("expected injected interruption")
	}
	// The checkpoint must contain exactly four committed segments.
	cp, err := loadCheckpoint(filepath.Join(opts.OutDir, "checkpoint.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cp.Committed) != 4 {
		t.Fatalf("committed=%d want 4", len(cp.Committed))
	}
	// Resuming continues and must reproduce the clean digest with no
	// duplicated segment.
	resumed, err := ResumeAlign(Options{Seed: 7, OutDir: opts.OutDir})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if resumed.ManifestSHA256 != clean.ManifestSHA256 {
		t.Fatalf("digest mismatch after resume: %s vs %s", resumed.ManifestSHA256, clean.ManifestSHA256)
	}
	if resumed.DuplicateSegments != 0 {
		t.Fatalf("duplicate segments=%d", resumed.DuplicateSegments)
	}
	if resumed.ResumedSegments != 4 {
		t.Fatalf("resumed_segments=%d want 4", resumed.ResumedSegments)
	}
}

// loadCheckpoint reads the checkpoint file for assertions.
func loadCheckpoint(path string) (*checkpointView, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var v checkpointView
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

// checkpointView is the subset of the checkpoint needed by tests.
type checkpointView struct {
	Committed []struct {
		Number int `json:"number"`
	} `json:"committed"`
	ManifestDigest string `json:"manifest_digest"`
}

func TestDemoP95UnderBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("timing check skipped in -short mode")
	}
	res, err := Demo(Options{Seed: 7, OutDir: t.TempDir(), Iterations: 30})
	if err != nil {
		t.Fatal(err)
	}
	if res.P95Ms > 250 {
		t.Fatalf("p95_ms=%.3f exceeds 250", res.P95Ms)
	}
	// A correct iteration count must not change the manifest digest.
	if res.ManifestSHA256 == "" {
		t.Fatalf("no digest")
	}
}

func TestFixturesCommand(t *testing.T) {
	out := t.TempDir()
	sum, err := WriteFixtures(out, 7)
	if err != nil {
		t.Fatal(err)
	}
	roles := []string{"wrap-mp4", "drift-a", "drift-b", "vfr-mp4", "loss-rtp", "loss-recovered-rtp", "truncated-mp4", "overlap-srt"}
	for _, role := range roles {
		name, ok := sum.Files[role]
		if !ok {
			t.Fatalf("missing fixture role %q", role)
		}
		if sum.Sizes[role] <= 0 {
			t.Fatalf("fixture %q is empty", role)
		}
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Fatalf("fixture %q not written: %v", role, err)
		}
	}
	// The truncated sample must be smaller than the wrap sample it cuts.
	if sum.Sizes["truncated-mp4"] >= sum.Sizes["wrap-mp4"] {
		t.Fatalf("truncated sample is not truncated")
	}
	// The loss copy must be smaller than the recovered copy.
	if sum.Sizes["loss-rtp"] >= sum.Sizes["loss-recovered-rtp"] {
		t.Fatalf("loss copy should be smaller than recovered copy")
	}
}

func TestScenarioVFR(t *testing.T) {
	res, err := Run(KindVFR, Options{Seed: 3, OutDir: t.TempDir()})
	if err != nil {
		t.Fatalf("vfr: %v", err)
	}
	if res.Segments == 0 || res.SyncErrorTic > 1 {
		t.Fatalf("res=%+v", res)
	}
}

func TestVFRDurationsAreNotConstant(t *testing.T) {
	// Generate a VFR MP4 and confirm the scanner sees at least two distinct
	// per-sample durations, so the VFR scenario is not silently CFR.
	data, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks:        []fixture.TrackSpec{vfrVideoSpec(1, 30, 0)},
		Seed:          9,
		VFR:           true,
		StartWithMoov: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	tl, err := mp4.Scan(bytes.NewReader(data), clock.Canonical, mp4.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	for _, s := range tl.Tracks[0].Samples {
		seen[s.Duration] = true
	}
	if len(seen) < 2 {
		t.Fatalf("VFR durations are constant: %v", seen)
	}
}

func TestResumeRecomputesPollutedCache(t *testing.T) {
	dir := t.TempDir()
	first, err := Demo(Options{Seed: 7, OutDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt one cached object in place.
	cacheDir := filepath.Join(dir, "align", "cache")
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	var corrupted bool
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".bin" {
			if err := os.WriteFile(filepath.Join(cacheDir, e.Name()), []byte("tampered"), 0o644); err != nil {
				t.Fatal(err)
			}
			corrupted = true
			break
		}
	}
	if !corrupted {
		t.Fatal("no cache object to corrupt")
	}
	second, err := ResumeDemo(Options{Seed: 7, OutDir: dir})
	if err != nil {
		t.Fatalf("resume after pollution: %v", err)
	}
	if second.CacheRepairs == 0 {
		t.Fatalf("expected cache repairs, got 0")
	}
	if second.ManifestSHA256 != first.ManifestSHA256 {
		t.Fatalf("digest changed after recompute: %s vs %s", second.ManifestSHA256, first.ManifestSHA256)
	}
	if second.DuplicateSegments != 0 {
		t.Fatalf("duplicate segments=%d", second.DuplicateSegments)
	}
}

func TestResumeRejectsChangedPlan(t *testing.T) {
	dir := t.TempDir()
	if _, err := Demo(Options{Seed: 7, OutDir: dir}); err != nil {
		t.Fatal(err)
	}
	// Tamper the recorded plan digest so the resumed plan no longer matches.
	p := filepath.Join(dir, "align", "checkpoint.json")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Replace(string(b), `"plan_digest": "`, `"plan_digest": "deadbeef`, 1)
	if s == string(b) {
		t.Fatalf("checkpoint has no plan_digest field to tamper")
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ResumeDemo(Options{Seed: 7, OutDir: dir}); !mserr.HasCode(err, mserr.CheckpointInvalid) {
		t.Fatalf("expected CheckpointInvalid, got %v", err)
	}
}

func TestManifestSourcesMatchFiles(t *testing.T) {
	// Every source digest recorded in the manifest must equal the SHA-256 of
	// the file it names, and every source file must exist.
	dir := t.TempDir()
	if _, err := Demo(Options{Seed: 7, OutDir: dir}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "align", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Sources []struct {
			Role   string `json:"role"`
			Name   string `json:"name"`
			Digest string `json:"digest"`
			Bytes  int64  `json:"bytes"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Sources) == 0 {
		t.Fatal("manifest has no sources")
	}
	for _, s := range doc.Sources {
		data, err := os.ReadFile(filepath.Join(dir, "align", s.Role))
		if err != nil {
			t.Fatalf("source file %s: %v", s.Role, err)
		}
		if digestBytes(data) != s.Digest || int64(len(data)) != s.Bytes {
			t.Fatalf("source %s digest/size mismatch", s.Role)
		}
	}
}

func TestFailureErrorsNameTrack(t *testing.T) {
	// Locate-to-input: the overlap error must name the subtitle track.
	_, err := Run(KindOverlap, Options{Seed: 3, OutDir: t.TempDir()})
	if err == nil {
		t.Fatal("expected error")
	}
	e, ok := mserr.From(err)
	if !ok {
		t.Fatalf("no structured error: %v", err)
	}
	if e.Track != "subs:en" {
		t.Fatalf("error track=%q want subs:en", e.Track)
	}
	if !e.HasLine {
		t.Fatalf("overlap error should carry a line")
	}
}
