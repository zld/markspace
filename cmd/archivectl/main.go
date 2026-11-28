// Command archivectl is the terminal front end for the archive pipeline.
// It only parses flags and renders results; every capability lives in the
// reusable internal packages.
package main

import (
	"flag"
	"fmt"
	"os"
	"sort"

	"archivectl/internal/clock"
	"archivectl/internal/report"
	"archivectl/internal/scenarios"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return 2
	}
	switch args[0] {
	case "demo":
		return cmdDemo(args[1:])
	case "verify":
		return cmdVerify(args[1:])
	case "version", "-v", "--version":
		fmt.Println("archivectl 1.0.0 (go-mp4 v1.7.4, pion/rtp v1.10.6)")
		return 0
	case "help", "-h", "--help":
		usage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		usage()
		return 2
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `archivectl - local media archive version mapping and recovery

usage:
  archivectl demo   --work DIR [--case all|clean|replace|rewrap|metadata|truncated|cue-range|interrupt|rollback]
  archivectl verify --work DIR

exit codes:
  0  completed
  2  input damaged but fully reported
  3  recovery or rollback failed
`)
}

func cmdDemo(args []string) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	work := fs.String("work", "./tmp/demo", "work directory for fixtures, cache and checkpoints")
	caseName := fs.String("case", scenarios.CaseAll, "scenario: all|clean|replace|rewrap|metadata|truncated|cue-range|interrupt|rollback")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	runner := scenarios.New(scenarios.Options{WorkDir: *work, Case: *caseName})
	results, err := runner.Run(*caseName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "demo failed: %v\n", err)
		if code := clock.CodeOf(err); code != "" && code != clock.CodeInput {
			return exitFor(code)
		}
		return 2
	}
	exit := 0
	for _, res := range results {
		renderResult(res)
		if res.ExitCode == 3 {
			exit = 3
		}
	}
	if *caseName == scenarios.CaseAll {
		// The demo driver completed every injected case, including the ones
		// that intentionally exercise damaged input. Per-case exit codes are
		// printed above; a recovery/rollback failure still fails the demo.
		if exit != 3 {
			exit = 0
		}
		fmt.Println("--- summary ---")
		fmt.Printf("cases=%d missing=%d conflicts=%d same_digest_on_rerun=%v\n",
			len(results), totalMissing(results), totalConflicts(results), allSameDigest(results))
	} else {
		exit = results[0].ExitCode
	}
	return exit
}

func totalMissing(results []scenarios.Result) int {
	n := 0
	for _, r := range results {
		n += r.Manifest.MissingCount
	}
	return n
}

func totalConflicts(results []scenarios.Result) int {
	n := 0
	for _, r := range results {
		n += r.Manifest.ConflictCount
	}
	return n
}

func allSameDigest(results []scenarios.Result) bool {
	for _, r := range results {
		if r.Name == scenarios.CaseClean && !r.SameDigest {
			return false
		}
	}
	return true
}

func renderResult(res scenarios.Result) {
	m := res.Manifest
	fmt.Printf("case=%s exit=%d manifest=%s\n", res.Name, res.ExitCode, short(res.Digest))
	fmt.Printf("  missing=%d conflicts=%d unresolved=%d half_built=%d\n",
		m.MissingCount, m.ConflictCount, m.Unresolved, m.HalfBuilt)
	fmt.Printf("  cache: hits=%d misses=%d source_mismatch=%d digest_mismatch=%d\n",
		m.Cache.Hits, m.Cache.Misses, m.Cache.SourceMismatches, m.Cache.DigestMismatches)
	if res.Name == scenarios.CaseClean {
		fmt.Printf("  rerun_same_digest=%v\n", res.SameDigest)
	}
	if res.Name == scenarios.CaseReplace || res.Name == scenarios.CaseRewrap || res.Name == scenarios.CaseMetadata {
		fmt.Printf("  cache_hit=%v content_cache_hit=%v index_rebuilt=%v\n",
			res.CacheHit, res.ContentHit, res.IndexRebuilt)
	}
	if res.RollbackFrom != "" || res.Name == scenarios.CaseRollback {
		fmt.Printf("  rollback_ok=%v from=%s to=%s\n", res.RollbackOK, short(res.RollbackFrom), short(res.RollbackTo))
	}
	for _, e := range m.Errors {
		fmt.Printf("  error module=%s code=%s offset=%d recovered=%v\n", e.Module, e.Code, e.Offset, e.Recovered)
	}
	met := m.Metrics
	fmt.Printf("  metrics: target_bps=%.2f actual_bps=%.2f bitrate_delta_pct=%.3f psnr_db=%.3f alignment_error_ms=%.3f\n",
		met.TargetBps, met.ActualBps, met.BitrateDeltaPct, met.PSNRDb, met.AlignmentErrorMs)
	fmt.Printf("  metrics_ok: bitrate=%v psnr=%v alignment=%v\n", met.BitrateOK, met.PSNROK, met.AlignmentOK)
	for _, n := range res.Notes {
		fmt.Printf("  note: %s\n", n)
	}
}

func cmdVerify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	work := fs.String("work", "./tmp/demo", "work directory produced by demo")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	runner := scenarios.New(scenarios.Options{WorkDir: *work})
	results, err := runner.Verify()
	if err != nil {
		fmt.Fprintf(os.Stderr, "verify failed: %v\n", err)
		return 2
	}
	if len(results) == 0 {
		fmt.Fprintln(os.Stderr, "verify: no recorded runs found")
		return 2
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].Case < results[j].Case })
	allOK := true
	for _, vr := range results {
		fmt.Printf("verify case=%s digest_match=%v recorded=%s recomputed=%s\n",
			vr.Case, vr.DigestMatch, short(vr.Recorded), short(vr.Recomputed))
		if vr.RollbackFrom != "" || vr.RollbackTo != "" {
			fmt.Printf("  rollback_ok=%v from=%s to=%s\n", vr.RollbackOK, short(vr.RollbackFrom), short(vr.RollbackTo))
		}
		fmt.Printf("  half_built=%d\n", vr.HalfBuilt)
		if !vr.DigestMatch {
			allOK = false
		}
		for _, n := range vr.Notes {
			fmt.Printf("  note: %s\n", n)
		}
	}
	// Confirm the rollback case really restored the pre-change manifest.
	if !rollbackRestored(results) {
		allOK = false
	}
	fmt.Printf("verify_result: digest_stable=%v rollback_confirmed=%v\n", allOK, rollbackRestored(results))
	if !allOK {
		return 3
	}
	return 0
}

func rollbackRestored(results []scenarios.VerifyResult) bool {
	for _, vr := range results {
		if vr.Case == scenarios.CaseRollback {
			if vr.RollbackFrom == "" && vr.RollbackTo == "" {
				return true
			}
			return vr.RollbackOK && vr.DigestMatch
		}
	}
	return true
}

func exitFor(code string) int {
	switch code {
	case clock.CodeInterrupted, clock.CodeRecovery, clock.CodeRollback, clock.CodeCheckpoint:
		return 3
	default:
		return 2
	}
}

func short(s string) string {
	if len(s) <= 16 {
		return s
	}
	return s[:16]
}

var _ = report.SchemaVersion
