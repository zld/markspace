package runner

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"archive-lab/internal/fixture"
	"archive-lab/internal/manifest/scan"
)

func TestRunCancellationResumesFromBoundary(t *testing.T) {
	root := t.TempDir()
	if _, err := fixture.Generate(root); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, ".state")
	normalRoot := filepath.Join(root, fixture.DirNormal)
	manifestPath := filepath.Join(normalRoot, fixture.PlaylistName)
	res, err := scan.Scan(context.Background(), state, normalRoot, manifestPath, scan.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := configFor(t, res.Index)
	cache, _ := NewCache(state)
	streamer := NewStreamer(cache, scan.Limits{})

	// Cancel before the run makes progress; at least zero or one segments
	// may complete depending on scheduling. The persisted entry must still
	// be resumable rather than poisoned.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, runErr := streamer.Run(ctx, res.Index, cfg, true)
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		t.Fatalf("unexpected error: %v", runErr)
	}

	// Resuming with a live context completes the whole plan and reports all
	// segments, proving the valid boundary was honored.
	report, hit, err := streamer.Run(context.Background(), res.Index, cfg, true)
	if err != nil {
		t.Fatal(err)
	}
	if hit {
		t.Fatal("cancelled run must not be a cache hit")
	}
	if report.CompletedSegs != report.TotalSegments {
		t.Fatalf("resume completed %d of %d segments", report.CompletedSegs, report.TotalSegments)
	}

	// A subsequent identical run is a cache hit with a stable digest.
	report2, hit2, err := streamer.Run(context.Background(), res.Index, cfg, true)
	if err != nil || !hit2 {
		t.Fatalf("final run must hit cache: %v %v", err, hit2)
	}
	if report2.ReportSHA != report.ReportSHA {
		t.Fatal("report digest unstable after resume")
	}
}

func TestFailedEntryRecordsStageAndSegment(t *testing.T) {
	root := t.TempDir()
	if _, err := fixture.Generate(root); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, ".state")
	truncRoot := filepath.Join(root, fixture.DirTruncated)
	manifestPath := filepath.Join(truncRoot, fixture.PlaylistName)
	res, err := scan.Scan(context.Background(), state, truncRoot, manifestPath, scan.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := configFor(t, res.Index)
	cache, _ := NewCache(state)
	streamer := NewStreamer(cache, scan.Limits{})

	_, _, runErr := streamer.Run(context.Background(), res.Index, cfg, true)
	if runErr == nil {
		t.Fatal("truncated input must fail")
	}
	key := Key(res.Index.InputDigest, cfg.Digest())
	entry := cache.Load(key)
	if entry == nil || entry.Status != StatusFailed {
		t.Fatalf("failed entry not persisted: %+v", entry)
	}
	if entry.FailedStage == "" || entry.FailedSegment == 0 {
		t.Fatalf("failure stage/segment not recorded: %+v", entry)
	}
	if len(entry.Completed) >= len(res.Index.Playlist.AllSegments()) {
		t.Fatal("failed run must not mark every segment complete")
	}
}
