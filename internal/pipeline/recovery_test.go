package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"archivectl/internal/checkpoint"
	"archivectl/internal/clock"
	"archivectl/internal/fixture"
	"archivectl/internal/report"
)

func TestInterruptThenResumeHasNoHalfBuild(t *testing.T) {
	dir := t.TempDir()
	video, srt, vtt, rtpPath := writeFixtures(t, dir)
	opts := baseOptions(dir, video, srt, vtt, rtpPath)
	opts.InterruptAtStage = checkpoint.StageSubtitle

	first, err := runOnce(opts)
	if err != nil {
		t.Fatal(err)
	}
	if first.ExitCode != ExitRecovery {
		t.Fatalf("interrupted exit=%d, want %d", first.ExitCode, ExitRecovery)
	}
	// The subtitle checkpoint is durable; staging must be clean.
	if files := stagingFiles(t, opts.WorkDir); len(files) != 0 {
		t.Fatalf("interrupt left staging: %v", files)
	}

	second, err := runOnce(opts)
	if err != nil {
		t.Fatal(err)
	}
	if second.ExitCode != ExitOK {
		t.Fatalf("resumed exit=%d errors=%+v", second.ExitCode, second.Errors)
	}
	if !second.Recovery.Resumed || second.Recovery.ResumeFrom != checkpoint.StageMerge {
		t.Fatalf("resume=%+v", second.Recovery)
	}
	if files := stagingFiles(t, opts.WorkDir); len(files) != 0 {
		t.Fatalf("resume left staging: %v", files)
	}

	// A third run is a pure reuse and must produce the same digest.
	third, err := runOnce(opts)
	if err != nil {
		t.Fatal(err)
	}
	if third.Digest != second.Digest || !third.SameDigest {
		t.Fatalf("resumed digest mismatch: %s vs %s", third.Digest, second.Digest)
	}
}

func TestMidStageFailurePurgedAndResumed(t *testing.T) {
	dir := t.TempDir()
	video, srt, vtt, rtpPath := writeFixtures(t, dir)
	opts := baseOptions(dir, video, srt, vtt, rtpPath)
	opts.FailStage = checkpoint.StageMerge

	first, err := runOnce(opts)
	if err != nil {
		t.Fatal(err)
	}
	if first.ExitCode != ExitRecovery {
		t.Fatalf("exit=%d", first.ExitCode)
	}
	if files := stagingFiles(t, opts.WorkDir); len(files) == 0 {
		t.Fatal("expected a staged partial artifact after mid-stage failure")
	}
	if _, err := os.Stat(filepath.Join(opts.WorkDir, "merge.json")); err == nil {
		t.Fatal("partial merge must not be committed")
	}

	clear := opts
	clear.FailStage = ""
	second, err := runOnce(clear)
	if err != nil {
		t.Fatal(err)
	}
	if second.ExitCode != ExitOK {
		t.Fatalf("resume exit=%d", second.ExitCode)
	}
	if files := stagingFiles(t, opts.WorkDir); len(files) != 0 {
		t.Fatalf("resume purged=%v", files)
	}
	if _, err := os.Stat(filepath.Join(opts.WorkDir, "merge.json")); err != nil {
		t.Fatal("resumed run should commit merge.json")
	}
}

func TestTruncatedMP4ReportsCodeAndOffset(t *testing.T) {
	dir := t.TempDir()
	video, srt, vtt, rtpPath := writeFixtures(t, dir)
	full := filepath.Join(dir, "full.mp4")
	if err := fixture.WriteMP4(full, fixture.VideoSpec{FPS: clock.Rate25, Frames: 50, Timescale: 25000, SampleSize: 400}); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(full)
	if err := fixture.WriteMP4(video, fixture.VideoSpec{
		FPS: clock.Rate25, Frames: 50, Timescale: 25000, SampleSize: 400, TruncateAt: st.Size() - 2000,
	}); err != nil {
		t.Fatal(err)
	}
	run, err := runOnce(baseOptions(dir, video, srt, vtt, rtpPath))
	if err != nil {
		t.Fatal(err)
	}
	if run.ExitCode != ExitInput {
		t.Fatalf("exit=%d", run.ExitCode)
	}
	found := false
	for _, e := range run.Errors {
		if e.Module == "mp4" && (e.Code == clock.CodeMP4Structure || e.Code == clock.CodeTruncated) {
			found = true
			if e.Offset < 0 {
				t.Fatalf("negative offset: %+v", e)
			}
			if !e.Recovered {
				t.Fatalf("structural error should be marked recovered: %+v", e)
			}
		}
	}
	if !found {
		t.Fatalf("no structural MP4 error: %+v", run.Errors)
	}
}

func TestOutOfRangeVTTReportsCodeAndOffset(t *testing.T) {
	dir := t.TempDir()
	video, srt, _, rtpPath := writeFixtures(t, dir)
	vtt := filepath.Join(dir, "bad.vtt")
	body := "WEBVTT\n\n00:00.520 --> 00:01.000\nok\n\n00:08.000 --> 00:09.000\nbeyond\n"
	if err := os.WriteFile(vtt, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	run, err := runOnce(baseOptions(dir, video, srt, vtt, rtpPath))
	if err != nil {
		t.Fatal(err)
	}
	if run.ExitCode != ExitInput {
		t.Fatalf("exit=%d", run.ExitCode)
	}
	found := false
	for _, e := range run.Errors {
		if e.Code == clock.CodeCueOutOfRange {
			found = true
			if e.Offset < 0 {
				t.Fatalf("negative offset: %+v", e)
			}
		}
	}
	if !found {
		t.Fatalf("no cue-out-of-range error: %+v", run.Errors)
	}
}

func TestSamePathReplacementMissesContentCache(t *testing.T) {
	dir := t.TempDir()
	video, srt, vtt, rtpPath := writeFixtures(t, dir)
	opts := baseOptions(dir, video, srt, vtt, rtpPath)
	if _, err := runOnce(opts); err != nil {
		t.Fatal(err)
	}
	if err := fixture.WriteMP4(video, fixture.VideoSpec{
		FPS: clock.Rate25, Frames: 50, Timescale: 25000, SampleSize: 640,
	}); err != nil {
		t.Fatal(err)
	}
	run, err := runOnce(opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range run.CacheEvents {
		if ev.Kind == "content" && ev.Status == "hit" {
			t.Fatalf("content cache must miss after same-path replacement: %+v", ev)
		}
	}
}

func TestRewrapReusesContentRebuildsIndex(t *testing.T) {
	dir := t.TempDir()
	video, srt, vtt, rtpPath := writeFixtures(t, dir)
	opts := baseOptions(dir, video, srt, vtt, rtpPath)
	if _, err := runOnce(opts); err != nil {
		t.Fatal(err)
	}
	if err := fixture.WriteMP4(video, fixture.VideoSpec{
		FPS: clock.Rate25, Frames: 50, Timescale: 25000, SampleSize: 400, ReorderMoovAfterMdat: true,
	}); err != nil {
		t.Fatal(err)
	}
	run, err := runOnce(opts)
	if err != nil {
		t.Fatal(err)
	}
	var contentHit, containerRebuilt bool
	for _, ev := range run.CacheEvents {
		if ev.Kind == "content" && ev.Status == "hit" {
			contentHit = true
		}
		if ev.Kind == "container" && ev.Rebuilt {
			containerRebuilt = true
		}
	}
	if !contentHit {
		t.Fatalf("content cache should hit after re-wrap: %+v", run.CacheEvents)
	}
	if !containerRebuilt {
		t.Fatalf("container index should rebuild after re-wrap: %+v", run.CacheEvents)
	}
}

func TestMetadataEditKeepsContainerIndex(t *testing.T) {
	dir := t.TempDir()
	video, srt, vtt, rtpPath := writeFixtures(t, dir)
	opts := baseOptions(dir, video, srt, vtt, rtpPath)
	if _, err := runOnce(opts); err != nil {
		t.Fatal(err)
	}
	if err := fixture.WriteMP4(video, fixture.VideoSpec{
		FPS: clock.Rate25, Frames: 50, Timescale: 25000, SampleSize: 400, UdtaTag: "title=restored",
	}); err != nil {
		t.Fatal(err)
	}
	run, err := runOnce(opts)
	if err != nil {
		t.Fatal(err)
	}
	var metadataRebuilt bool
	for _, ev := range run.CacheEvents {
		if ev.Kind == "metadata" && ev.Rebuilt {
			metadataRebuilt = true
		}
		if ev.Kind == "container" && ev.Rebuilt {
			t.Fatalf("container index must survive a metadata-only edit: %+v", run.CacheEvents)
		}
	}
	if !metadataRebuilt {
		t.Fatalf("metadata index should rebuild: %+v", run.CacheEvents)
	}
}

func TestRollbackReportsBeforeAfterDigest(t *testing.T) {
	dir := t.TempDir()
	video, srt, vtt, rtpPath := writeFixtures(t, dir)
	opts := baseOptions(dir, video, srt, vtt, rtpPath)
	base, err := runOnce(opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.WriteMP4(video, fixture.VideoSpec{
		FPS: clock.Rate25, Frames: 50, Timescale: 25000, SampleSize: 640,
	}); err != nil {
		t.Fatal(err)
	}
	changed, err := runOnce(opts)
	if err != nil {
		t.Fatal(err)
	}
	if changed.Digest == base.Digest {
		t.Fatal("content change should change the digest")
	}
	store, err := checkpoint.Open(checkpoint.Options{Dir: filepath.Join(opts.WorkDir, "checkpoints")})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Load(opts.RunID)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := store.RollbackToPrev(st, "test rollback")
	if err != nil {
		t.Fatal(err)
	}
	if !rb.Success || rb.FromManifest != changed.Digest || rb.ToManifest != base.Digest {
		t.Fatalf("rollback=%+v base=%s changed=%s", rb, base.Digest, changed.Digest)
	}
	loaded, err := store.Load(opts.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Manifest != base.Digest || len(loaded.Rollbacks) != 1 {
		t.Fatalf("persisted rollback state=%+v", loaded)
	}
}

func TestCorruptCheckpointIsReported(t *testing.T) {
	dir := t.TempDir()
	video, srt, vtt, rtpPath := writeFixtures(t, dir)
	opts := baseOptions(dir, video, srt, vtt, rtpPath)
	if _, err := runOnce(opts); err != nil {
		t.Fatal(err)
	}
	ckpt := filepath.Join(opts.WorkDir, "checkpoints", opts.RunID+".json")
	data, _ := os.ReadFile(ckpt)
	data[len(data)/2] ^= 0xff
	if err := os.WriteFile(ckpt, data, 0o644); err != nil {
		t.Fatal(err)
	}
	run, err := runOnce(opts)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range run.Errors {
		if e.Module == "checkpoint" && e.Code == clock.CodeCheckpoint {
			found = true
		}
	}
	if !found {
		t.Fatalf("corrupt checkpoint not reported: %+v", run.Errors)
	}
}

func stagingFiles(t *testing.T, workDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(workDir, "staging"))
	if err != nil {
		return nil
	}
	var out []string
	for _, de := range entries {
		out = append(out, de.Name())
	}
	return out
}

var _ = report.SchemaVersion

func TestTornCheckpointWriteIsPurgedAndRebuilt(t *testing.T) {
	dir := t.TempDir()
	video, srt, vtt, rtpPath := writeFixtures(t, dir)
	opts := baseOptions(dir, video, srt, vtt, rtpPath)
	opts.TearCheckpointWrite = true

	first, err := runOnce(opts)
	if err != nil {
		t.Fatal(err)
	}
	if first.ExitCode != ExitRecovery {
		t.Fatalf("torn checkpoint exit=%d, want %d", first.ExitCode, ExitRecovery)
	}
	ckpt := filepath.Join(opts.WorkDir, "checkpoints", opts.RunID+".json")
	if _, err := os.Stat(ckpt + ".tmp"); err != nil {
		t.Fatalf("expected a stray .tmp checkpoint: %v", err)
	}
	if _, err := os.Stat(ckpt); err == nil {
		t.Fatal("torn checkpoint must not be visible as durable")
	}

	clean := opts
	clean.TearCheckpointWrite = false
	second, err := runOnce(clean)
	if err != nil {
		t.Fatal(err)
	}
	if second.ExitCode != ExitOK {
		t.Fatalf("recovery exit=%d errors=%+v", second.ExitCode, second.Errors)
	}
	if second.Recovery.StagingPurged == 0 {
		t.Fatal("recovery should report purged staging")
	}
	if _, err := os.Stat(ckpt + ".tmp"); err == nil {
		t.Fatal("stray .tmp should be purged")
	}
	if files := stagingFiles(t, opts.WorkDir); len(files) != 0 {
		t.Fatalf("staging left behind: %v", files)
	}
}

func TestLostPriorCheckpointRecoversAndRematches(t *testing.T) {
	dir := t.TempDir()
	video, srt, vtt, rtpPath := writeFixtures(t, dir)
	opts := baseOptions(dir, video, srt, vtt, rtpPath)
	baseline, err := runOnce(opts)
	if err != nil {
		t.Fatal(err)
	}
	// Lose the checkpoint mid-run: only a corrupt .tmp survives.
	torn := opts
	torn.TearPreviousCheckpointAt = checkpoint.StageMerge
	if _, err := runOnce(torn); err != nil {
		t.Fatal(err)
	}
	ckpt := filepath.Join(opts.WorkDir, "checkpoints", opts.RunID+".json")
	if _, err := os.Stat(ckpt + ".tmp"); err != nil {
		t.Fatalf("expected stray .tmp: %v", err)
	}
	recovered, err := runOnce(opts)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.ExitCode != ExitOK {
		t.Fatalf("exit=%d errors=%+v", recovered.ExitCode, recovered.Errors)
	}
	if recovered.Digest != baseline.Digest {
		t.Fatalf("recovered digest %s != baseline %s", recovered.Digest, baseline.Digest)
	}
}
