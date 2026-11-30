package runner

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"archive-lab/internal/fixture"
	"archive-lab/internal/manifest/scan"
	"archive-lab/internal/media"
	"archive-lab/internal/media/quality"
)

func setupStage(t *testing.T, stateRoot, stage string) (*scan.Index, bool) {
	t.Helper()
	root := filepath.Join(stateRoot, stage)
	manifestPath := filepath.Join(root, fixture.PlaylistName)
	res, err := scan.Scan(context.Background(),
		filepath.Join(stateRoot, ".state"), root, manifestPath, scan.Limits{})
	if err != nil {
		t.Fatalf("scan %s: %v", stage, err)
	}
	return res.Index, res.Rebuilt
}

func configFor(t *testing.T, idx *scan.Index) *quality.Config {
	t.Helper()
	rep := idx.Playlist.Representations[0]
	var profiles []quality.SegmentProfile
	for _, s := range rep.Segments {
		var ref int64
		for _, f := range idx.Files {
			if f.Path == s.URI {
				ref = f.Size
			}
		}
		profiles = append(profiles, quality.SegmentProfile{
			Seq: s.Seq, SampleCount: fixture.SampleCountForTest(),
			DurationNanos: s.DurationNanos, ReferenceBytes: ref,
		})
	}
	cfg, err := quality.Solve(quality.Constraints{
		TargetBps: 800000, MaxBps: 900000, MinPSNR: 35, BudgetMs: 5000,
	}, profiles)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestRunNormalAndCacheHit(t *testing.T) {
	root := t.TempDir()
	if _, err := fixture.Generate(root); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, ".state")
	cache, err := NewCache(state)
	if err != nil {
		t.Fatal(err)
	}
	streamer := NewStreamer(cache, scan.Limits{})
	ctx := context.Background()

	idx, rebuilt := setupStage(t, root, fixture.DirNormal)
	cfg := configFor(t, idx)

	report, hit, err := streamer.Run(ctx, idx, cfg, rebuilt)
	if err != nil {
		t.Fatal(err)
	}
	if hit || report.CacheState != StatusMiss {
		t.Fatalf("first run must be a miss: hit=%v cache=%s", hit, report.CacheState)
	}
	if !report.IndexRebuilt {
		t.Fatal("first scan must report rebuilt")
	}
	if err := assertAcceptance(report); err != nil {
		t.Fatal(err)
	}

	// Repeated identical run: index reused, cache hit, identical report hash.
	idx2, rebuilt2 := setupStage(t, root, fixture.DirNormal)
	cfg2 := configFor(t, idx2)
	report2, hit2, err := streamer.Run(ctx, idx2, cfg2, rebuilt2)
	if err != nil {
		t.Fatal(err)
	}
	if !hit2 || report2.CacheState != StatusHit || rebuilt2 {
		t.Fatalf("repeat must hit cache and reuse index: %+v", report2)
	}
	if report2.ReportSHA != report.ReportSHA {
		t.Fatalf("report digest changed: %s vs %s", report.ReportSHA, report2.ReportSHA)
	}
}

func TestRunReplacementChangesDigest(t *testing.T) {
	root := t.TempDir()
	if _, err := fixture.Generate(root); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, ".state")
	cache, _ := NewCache(state)
	streamer := NewStreamer(cache, scan.Limits{})

	idxA, _ := setupStage(t, root, fixture.DirNormal)
	repA, _, err := streamer.Run(context.Background(), idxA, configFor(t, idxA), true)
	if err != nil {
		t.Fatal(err)
	}
	idxB, rebuiltB := setupStage(t, root, fixture.DirReplace)
	if !rebuiltB {
		t.Fatal("same-path replacement must rebuild index")
	}
	if idxB.InputDigest == idxA.InputDigest {
		t.Fatal("replacement input digest unchanged")
	}
	repB, hitB, err := streamer.Run(context.Background(), idxB, configFor(t, idxB), rebuiltB)
	if err != nil {
		t.Fatal(err)
	}
	if hitB || repB.CacheState != StatusMiss {
		t.Fatal("new input digest must be a cache miss")
	}
	if repB.InputSHA == repA.InputSHA || repB.ReportSHA == repA.ReportSHA {
		t.Fatal("replacement must produce new digests")
	}
}

func TestRunTruncatedSegmentIsLocated(t *testing.T) {
	root := t.TempDir()
	if _, err := fixture.Generate(root); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, ".state")
	cache, _ := NewCache(state)
	streamer := NewStreamer(cache, scan.Limits{})
	truncRoot := filepath.Join(root, fixture.DirTruncated)
	manifestPath := filepath.Join(truncRoot, fixture.PlaylistName)

	// Hashing succeeds (bytes are readable); structural damage must surface
	// during the runner's mp4 measure stage, never be silently skipped.
	res, err := scan.Scan(context.Background(), state, truncRoot, manifestPath, scan.Limits{})
	if err != nil {
		t.Fatalf("scan should hash bytes, got %v", err)
	}
	cfg := configFor(t, res.Index)
	_, _, runErr := streamer.Run(context.Background(), res.Index, cfg, res.Rebuilt)
	var le *media.LocatableError
	if !errors.As(runErr, &le) {
		t.Fatalf("expected locatable error, got %v", runErr)
	}
	if le.Loc.Path == "" || (le.Loc.SegmentSeq == 0 && le.Loc.ByteOffset == 0) {
		t.Fatalf("error must name path and segment/offset: %v", le)
	}
	// The failed run persisted no complete cache entry for the key.
	if got := cache.Load(Key(res.Index.InputDigest, cfg.Digest())); got != nil &&
		got.Status == StatusComplete {
		t.Fatal("failed run must not commit a complete cache entry")
	}
}

func TestConfigChangeOnlyRotatesCache(t *testing.T) {
	root := t.TempDir()
	if _, err := fixture.Generate(root); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, ".state")
	cache, _ := NewCache(state)
	streamer := NewStreamer(cache, scan.Limits{})
	idx, rebuilt := setupStage(t, root, fixture.DirNormal)
	cfg1 := configFor(t, idx)
	if _, _, err := streamer.Run(context.Background(), idx, cfg1, rebuilt); err != nil {
		t.Fatal(err)
	}
	// Same index, different config digest -> miss but index file still present.
	cfg2, err := quality.Solve(quality.Constraints{
		TargetBps: 700000, MaxBps: 900000, MinPSNR: 35, BudgetMs: 5000,
	}, profilesOf(idx))
	if err != nil {
		t.Fatal(err)
	}
	_, hit, err := streamer.Run(context.Background(), idx, cfg2, rebuilt)
	if err != nil || hit {
		t.Fatalf("config change must miss: %v %v", err, hit)
	}
	normalRoot := filepath.Join(root, fixture.DirNormal)
	if _, err := scan.Scan(context.Background(), state, normalRoot,
		filepath.Join(normalRoot, fixture.PlaylistName), scan.Limits{}); err != nil {
		t.Fatalf("input index must remain valid: %v", err)
	}
}

func profilesOf(idx *scan.Index) []quality.SegmentProfile {
	rep := idx.Playlist.Representations[0]
	out := make([]quality.SegmentProfile, 0, len(rep.Segments))
	for _, s := range rep.Segments {
		var ref int64
		for _, f := range idx.Files {
			if f.Path == s.URI {
				ref = f.Size
			}
		}
		out = append(out, quality.SegmentProfile{
			Seq: s.Seq, SampleCount: fixture.SampleCountForTest(),
			DurationNanos: s.DurationNanos, ReferenceBytes: ref,
		})
	}
	return out
}

func assertAcceptance(r *Report) error {
	if r.TargetBps != 800000 || r.ActualBps <= 0 {
		return errors.New("bitrate fields missing")
	}
	if r.BitrateErrorPct > 5 || r.BitrateErrorPct < -5 {
		return fmt.Errorf("bitrate error %.3f%% exceeds 5%%", r.BitrateErrorPct)
	}
	if !r.PSNRAvailable || r.PSNRDB < 35 {
		return fmt.Errorf("psnr unavailable or below 35dB: %v %.2f", r.PSNRAvailable, r.PSNRDB)
	}
	if r.PlaylistDriftMs > 1.0 {
		return fmt.Errorf("drift %.3fms exceeds 1ms", r.PlaylistDriftMs)
	}
	if r.InputSHA == "" || r.ConfigSHA == "" || r.ReportSHA == "" {
		return errors.New("digest fields missing")
	}
	return nil
}
