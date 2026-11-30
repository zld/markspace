// Command avpipe is a terminal-only driver over the avpipe library: it
// generates fixtures, runs the index/repair/config/stream pipeline and
// verifies the resulting manifest.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"avpipe/internal/config"
	"avpipe/internal/fixture"
	"avpipe/internal/manifest"
	"avpipe/internal/model"
	"avpipe/internal/repair"
	"avpipe/internal/scan"
	"avpipe/internal/stream"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return model.ExitInvalid
	}
	switch args[0] {
	case "fixture":
		return cmdFixture(args[1:], stdout, stderr)
	case "run":
		return cmdRun(args[1:], stdout, stderr)
	case "verify":
		return cmdVerify(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		usage(stdout)
		return model.ExitOK
	default:
		fmt.Fprintf(stderr, "avpipe: unknown command %q\n", args[0])
		usage(stderr)
		return model.ExitInvalid
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `usage:
  avpipe fixture --case normal|damaged --out DIR
  avpipe run --input DIR [--max-kbps N] [--budget-ms N] [--coverage F]
             [--stop-after N] [--resume]
  avpipe verify --input DIR [--out DIR] [--max-kbps N]
`)
}

func cmdFixture(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	fs.SetOutput(stderr)
	c := fs.String("case", "normal", "fixture case: normal or damaged")
	out := fs.String("out", "", "output directory")
	if err := fs.Parse(args); err != nil {
		return model.ExitInvalid
	}
	res, err := fixture.Generate(fixture.Options{Case: fixture.Case(*c), Out: *out})
	if err != nil {
		fmt.Fprintf(stderr, "avpipe fixture: %v\n", err)
		return exitFor(err)
	}
	fmt.Fprintf(stdout, "fixture case=%s out=%s tracks=%d samples=%d boundaries=%d repairable=%d damaged=%t\n",
		*c, *out, res.TrackCount, res.Samples, res.Boundaries, res.Repairable, res.Damaged)
	return model.ExitOK
}

func cmdRun(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	input := fs.String("input", "", "generated input directory")
	maxKbps := fs.Int("max-kbps", 900, "maximum output bitrate in kbps")
	budgetMS := fs.Int("budget-ms", 80, "processing time budget in milliseconds")
	coverage := fs.Float64("coverage", 0.75, "target sample coverage")
	stopAfter := fs.Int("stop-after", 0, "inject interruption after N newly written samples")
	resume := fs.Bool("resume", false, "resume from the last checkpoint")
	maxSamples := fs.Int("max-samples", scan.DefaultMaxSamples, "per-track in-memory sample cap")
	outDir := fs.String("out", "", "output directory (default INPUT/out)")
	if err := fs.Parse(args); err != nil {
		return model.ExitInvalid
	}
	if *input == "" {
		fmt.Fprintln(stderr, "avpipe run: --input is required")
		return model.ExitInvalid
	}
	if *outDir == "" {
		*outDir = manifest.OutputDir(*input)
	}

	idx, err := scan.Load(scan.Options{InputDir: *input, MaxSamples: *maxSamples})
	if err != nil {
		fmt.Fprintf(stderr, "avpipe run: index: %v\n", err)
		return exitFor(err)
	}
	rep := repair.Repair(idx)
	lim := config.Limits{TargetCoverage: *coverage, MaxKbps: *maxKbps, BudgetMS: *budgetMS}
	measure := config.Measure(idx, rep, 0)
	cfg := config.Derive(idx, rep, lim, measure)
	printRunHeader(stdout, idx, rep, cfg, lim)
	if !cfg.Feasible {
		fmt.Fprintf(stderr, "avpipe run: infeasible: %s\n", cfg.InfeasibleReason)
		return model.ExitInfeasible
	}

	res, runErr := stream.Run(idx, rep, cfg, lim, stream.Options{
		OutputDir: *outDir, StopAfter: *stopAfter, Resume: *resume,
	})
	if res != nil {
		printRunResult(stdout, res, idx, rep, cfg)
	}
	if runErr != nil {
		var target *model.Error
		if errors.As(runErr, &target) && target.Code == model.CodeInterrupted {
			fmt.Fprintf(stdout, "state=streaming checkpoint_sample=%d\n", res.LastSample+1)
			return model.ExitInterrupted
		}
		fmt.Fprintf(stderr, "avpipe run: %v\n", runErr)
		return exitFor(runErr)
	}
	if res != nil {
		for _, issue := range res.Issues {
			fmt.Fprintf(stdout, "issue %s\n", issue.Error())
		}
	}
	// The run validates its own output before it may be called committed.
	vr, verr := manifest.VerifyWith(manifest.VerifyOptions{InputDir: *input, OutDir: *outDir, MaxKbps: *maxKbps, MaxSamples: *maxSamples})
	if verr != nil {
		fmt.Fprintf(stdout, "manifest=invalid failures=%d\n", len(vr.Failures))
		for _, f := range vr.Failures {
			fmt.Fprintf(stdout, "manifest_failure %s\n", f)
		}
		fmt.Fprintf(stderr, "avpipe run: verify: %v\n", verr)
		return model.ExitInvalid
	}
	fmt.Fprintln(stdout, "manifest=valid")
	for _, tr := range rep.Tracks {
		if tr.Stopped && tr.StopIssue != nil && tr.StopIssue.Code == model.CodeInvalidTimestamp {
			return model.ExitDamaged
		}
	}
	return model.ExitOK
}

func printRunHeader(w io.Writer, idx *scan.Index, rep *repair.Report, cfg *config.Config, lim config.Limits) {
	fmt.Fprintf(w, "tracks=%d boundaries=%d repairable=%d\n", len(idx.Tracks), idx.Boundaries(), rep.Repairable)
	for _, r := range cfg.Rationale {
		fmt.Fprintf(w, "config item=%s measured=%q constraint=%q decision=%q\n", r.Item, r.Measured, r.Constraint, r.Decision)
	}
	fmt.Fprintf(w, "config_kbps=%d budget_ms=%d coverage=%.4f max_kbps=%d\n", cfg.Kbps, cfg.BudgetMS, cfg.Coverage, lim.MaxKbps)
}

func printRunResult(w io.Writer, res *stream.RunResult, idx *scan.Index, rep *repair.Report, cfg *config.Config) {
	for _, tr := range rep.Tracks {
		for _, c := range tr.Corrections {
			fmt.Fprintf(w, "boundary track=%d sample=%d kind=%s raw_ns=%d corrected_ns=%d offset_ns=%d input_offset=%d recoverable=%t\n",
				c.Track, c.Sample, c.Kind, c.RawNS, c.CorrectedNS, c.OffsetNS, c.InputOffset, c.Recoverable)
		}
	}
	hash := short(res.OutputHash)
	if hash == "" {
		hash = "pending"
	}
	fmt.Fprintf(w, "state=%s samples=%d resume_from=%d duplicate=%d manifest_diff=%d output_hash=%s manifest=%s\n",
		res.State, res.Delivered, res.ResumeFrom, res.Duplicates, res.ManifestDiff, hash, res.ManifestPath)
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func cmdVerify(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	input := fs.String("input", "", "generated input directory")
	outDir := fs.String("out", "", "output directory (default INPUT/out)")
	maxKbps := fs.Int("max-kbps", 0, "override bitrate limit")
	maxSamples := fs.Int("max-samples", scan.DefaultMaxSamples, "per-track in-memory sample cap")
	if err := fs.Parse(args); err != nil {
		return model.ExitInvalid
	}
	if *input == "" {
		fmt.Fprintln(stderr, "avpipe verify: --input is required")
		return model.ExitInvalid
	}
	if *outDir == "" {
		*outDir = manifest.OutputDir(*input)
	}
	rep, err := manifest.VerifyWith(manifest.VerifyOptions{InputDir: *input, OutDir: *outDir, MaxKbps: *maxKbps, MaxSamples: *maxSamples})
	for _, c := range rep.Checks {
		status := "ok"
		if !c.OK {
			status = "FAIL"
		}
		fmt.Fprintf(stdout, "verify %s status=%s expected=%q actual=%q\n", c.Name, status, c.Expected, c.Actual)
	}
	if err != nil {
		fmt.Fprintf(stdout, "manifest=invalid failures=%d\n", len(rep.Failures))
		fmt.Fprintf(stderr, "avpipe verify: %v\n", err)
		return exitFor(err)
	}
	fmt.Fprintln(stdout, "manifest=valid")
	return model.ExitOK
}

func exitFor(err error) int {
	if errors.Is(err, os.ErrNotExist) {
		return model.ExitInvalid
	}
	return model.ExitCode(err)
}
