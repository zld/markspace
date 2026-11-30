// Command medialab is the acceptance entry point for the media processing
// kernel. It generates fixtures, verifies checklists and migrates schemas;
// all logic lives in the reusable internal packages.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"medialab/internal/clock"
	"medialab/internal/fixtures"
	"medialab/internal/manifest"
	"medialab/internal/migrate"
	"medialab/internal/plan"
	"medialab/internal/verify"
)

// Exit codes form part of the tool's contract.
const (
	exitOK       = 0
	exitFailure  = 1
	exitCorrupt  = 2
	exitRollback = 3
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return exitFailure
	}
	switch args[0] {
	case "fixture":
		return runFixture(args[1:])
	case "verify":
		return runVerify(args[1:])
	case "migrate":
		return runMigrate(args[1:])
	case "-h", "--help", "help":
		usage()
		return exitOK
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		usage()
		return exitFailure
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `medialab - local media processing kernel

usage:
  medialab fixture --dir DIR
      generate fixture media and manifests in DIR

  medialab verify --manifest FILE [--quality Q] [--max-bitrate B]
                  [--budget-ms MS] [--expect-error]
      parse, index and verify a checklist. Exit 2 means a corruption was
      detected and located; --expect-error only asserts that detection
      happens, it does not change the exit code.

  medialab migrate --manifest FILE [--to v2] [--fail-at STAGE]
                   [--verify-rollback] [--output FILE]
      migrate a checklist. With --verify-rollback a commit failure is
      injected on purpose to prove the original is restored; exit 3 means
      the restored bytes did not match the original hash.

exit codes: 0 ok, 1 usage/unexpected failure, 2 corruption detected,
            3 rollback verification failed
`)
}

func runFixture(args []string) int {
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	dir := fs.String("dir", ".tmp/media", "output directory")
	if err := fs.Parse(args); err != nil {
		return exitFailure
	}
	sum, err := fixtures.Generate(*dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fixture: %v\n", err)
		return exitFailure
	}
	fmt.Printf("fixture_dir=%s\n", *dir)
	fmt.Printf("audio_segments=%d\n", sum.AudioSegments)
	fmt.Printf("video_segments=%d\n", sum.VideoSegments)
	fmt.Printf("rtp_packets=%d\n", sum.RTPPackets)
	fmt.Printf("manifest=%s\n", filepath.Join(*dir, fixtures.V1Manifest))
	fmt.Printf("corrupt_manifest=%s\n", filepath.Join(*dir, fixtures.CorruptJSON))
	fmt.Printf("conflict_manifest=%s\n", filepath.Join(*dir, fixtures.ConflictJSON))
	return exitOK
}

func runVerify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	path := fs.String("manifest", "", "manifest file")
	quality := fs.Float64("quality", 0.95, "minimum quality floor in [0,1]")
	maxBitrate := fs.Int64("max-bitrate", 0, "total output bitrate ceiling in bits/s")
	budgetMs := fs.Int64("budget-ms", 0, "processing budget in milliseconds")
	expectError := fs.Bool("expect-error", false, "expect a detected corruption")
	if err := fs.Parse(args); err != nil {
		return exitFailure
	}
	if *path == "" {
		fmt.Fprintln(os.Stderr, "verify: --manifest is required")
		return exitFailure
	}

	corrupt, err := verifyManifest(*path, plan.Metrics{
		QualityFloor: *quality, MaxBitrate: *maxBitrate, BudgetMs: *budgetMs,
	})
	if err != nil {
		if *expectError {
			fmt.Println("expected_error=detected")
		}
		return exitCorrupt
	}
	if corrupt {
		if *expectError {
			fmt.Println("expected_error=detected")
		}
		return exitCorrupt
	}
	if *expectError {
		fmt.Fprintln(os.Stderr, "verify: expected a corruption but none was found")
		return exitFailure
	}
	return exitOK
}

// verifyManifest loads and verifies a manifest, printing the report. It
// returns corrupt=true when a locatable failure was detected.
func verifyManifest(path string, metrics plan.Metrics) (bool, error) {
	m, err := manifest.Load(path)
	if err != nil {
		printLocatable(err)
		return true, err
	}
	rep, err := verify.Verify(m, verify.Options{ManifestPath: path, Metrics: metrics})
	if err != nil {
		printLocatable(err)
		return true, err
	}

	fmt.Printf("manifest=%s\n", path)
	fmt.Printf("version=%s\n", m.Version)
	fmt.Printf("files_checked=%d\n", rep.FilesChecked)
	fmt.Printf("roundtrip_rate=%.3f\n", rep.RoundTripRate)
	fmt.Printf("keyframe_hit_rate=%.3f\n", rep.KeyframeHitRate)
	fmt.Printf("segment_hash_match=%d\n", rep.SegmentHashMatch)
	fmt.Printf("segment_hashes=%d\n", rep.SegmentHashCount)
	if len(rep.RTP) > 0 {
		for i, obs := range rep.RTP {
			if obs.HasCaptureTime {
				fmt.Printf("rtp_%d=capture_ts:%d ssrc:%d\n", i, obs.CaptureTimestamp, obs.SSRC)
			} else {
				fmt.Printf("rtp_%d=no_capture_time rtp_ts:%d\n", i, obs.RTPTimestamp)
			}
		}
	}
	for _, s := range rep.Segments {
		status := "ok"
		switch {
		case s.Err != nil:
			status = "error"
		case !s.Match:
			status = "mismatch"
		}
		fmt.Printf("segment track=%d name=%s status=%s\n", s.TrackID, s.Name, status)
	}

	corrupt := false
	for _, f := range rep.Failures {
		corrupt = true
		printLocatable(f)
	}
	if rep.Plan != nil {
		printPlan(rep.Plan)
	}
	if rep.PlanErr != nil {
		fmt.Fprintf(os.Stderr, "plan_error: %v\n", rep.PlanErr)
		corrupt = true
	}
	if rep.FailingFiles > 0 {
		corrupt = true
	}
	// A recomputed digest that disagrees with the manifest, or a segment
	// that could not be read, is corruption even when no other failure was
	// recorded.
	for _, s := range rep.Segments {
		if s.Err != nil || !s.Match {
			corrupt = true
		}
	}
	return corrupt, nil
}

func printPlan(cfg *plan.Config) {
	fmt.Printf("plan_total_bitrate=%d\n", cfg.TotalBitrate)
	fmt.Printf("plan_estimate_ms=%d\n", cfg.EstimateMs)
	for _, tp := range cfg.Tracks {
		fmt.Printf("plan_track=%d kind=%s codec=%s quality=%.3f bitrate=%d encode_ms=%d\n",
			tp.TrackID, tp.Kind, tp.OutputCodec, tp.EstimatedQuality, tp.TargetBitrate, tp.EstimatedEncodeMs)
		for _, e := range tp.Explanation {
			fmt.Printf("plan_track_%d_explain=%s\n", tp.TrackID, e)
		}
	}
	for _, c := range cfg.Constraints {
		fmt.Printf("constraint name=%s bound=%s source=%s\n", c.Name, c.Bound, c.Source)
	}
	for _, u := range cfg.Unmet {
		fmt.Printf("unmet=%s\n", u)
	}
}

func runMigrate(args []string) int {
	fs := flag.NewFlagSet("migrate", flag.ContinueOnError)
	path := fs.String("manifest", "", "source manifest file")
	to := fs.String("to", "v2", "target schema version")
	failAt := fs.String("fail-at", "", "inject a failure at validate, stage or commit")
	verifyRollback := fs.Bool("verify-rollback", false, "require a byte-exact rollback after failure")
	output := fs.String("output", "", "output path (default: sibling .v2.json)")
	if err := fs.Parse(args); err != nil {
		return exitFailure
	}
	if *path == "" {
		fmt.Fprintln(os.Stderr, "migrate: --manifest is required")
		return exitFailure
	}
	if *output == "" {
		*output = migrate.DefaultOutputPath(*path, manifest.Version(*to))
	}

	// When rollback is requested, always inject a commit failure so the
	// restoration path is exercised on purpose.
	failStage := migrate.Stage(*failAt)
	if failStage == "" && *verifyRollback {
		failStage = migrate.StageCommit
	}

	res, err := migrate.Run(migrate.Options{
		ManifestPath: *path,
		OutputPath:   *output,
		To:           manifest.Version(*to),
		FailAt:       failStage,
	})
	if res != nil {
		fmt.Printf("original_hash=%s\n", res.OriginalHash)
		if res.BackupHash != "" {
			fmt.Printf("backup_hash=%s\n", res.BackupHash)
		}
		if res.OutputHash != "" {
			fmt.Printf("output_hash=%s\n", res.OutputHash)
		}
		if res.RolledBack {
			fmt.Printf("rolled_back=1\n")
			fmt.Printf("rollback_hash_match=%d\n", boolInt(res.RollbackHashMatch))
		}
		for _, s := range res.CompletedStages {
			fmt.Printf("stage_completed=%s\n", s)
		}
		fmt.Printf("output=%s\n", res.OutputPath)
	}
	if err != nil {
		printLocatable(err)
		if *verifyRollback {
			// The injected failure is expected; the contract checks that
			// the restored manifest is byte-identical to the original.
			if res != nil && res.RolledBack && res.RollbackHashMatch {
				return exitOK
			}
			fmt.Println("rollback_hash_match=0")
			return exitRollback
		}
		return exitFailure
	}
	if *verifyRollback {
		// No failure was injected, so rollback was never proven.
		fmt.Println("rollback_hash_match=0")
		return exitRollback
	}
	return exitOK
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// printLocatable renders an error's track, offset and stage when present.
func printLocatable(err error) {
	if err == nil {
		return
	}
	if track, offset, stage, ok := clock.Fields(err); ok {
		fmt.Fprintf(os.Stderr, "error stage=%s track=%d offset=%d: %s\n",
			stage, track, offset, unwrapMessage(err))
		return
	}
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
}

func unwrapMessage(err error) string {
	var e *clock.Error
	if errors.As(err, &e) && e.Err != nil {
		return e.Err.Error()
	}
	return err.Error()
}
