// Command mediacross is the terminal entry point for the media handover
// pipeline. It generates its own fixtures, remuxes them losslessly and prints
// one auditable line per sample plus a stable case digest.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"mediacross/internal/pipeline"
	"mediacross/internal/report"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr *os.File) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: mediacross verify [--case normal|damaged|boundary|recover|all] [--workdir DIR]")
		return 2
	}
	switch args[0] {
	case "verify":
		return verify(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n", args[0])
		return 2
	}
}

func verify(args []string, stdout, stderr *os.File) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	caseArg := fs.String("case", "all", "case to run: normal, damaged, boundary, recover, or all")
	workDir := fs.String("workdir", "", "directory for generated fixtures (default: a temporary directory)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	names, err := selectCases(*caseArg)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	root, err := pipeline.EnsureWorkDir(*workDir)
	if err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 2
	}

	worst := pipeline.ExitOK
	digests := map[string]string{}
	for _, name := range names {
		outcome, err := pipeline.RunCase(name, root)
		if err != nil {
			fmt.Fprintf(stderr, "case %s: %v\n", name, err)
			worst = maxExit(worst, pipeline.ExitInputError)
			continue
		}
		printOutcome(stdout, outcome)
		code := pipeline.ExitCodeFor(outcome)
		digests[name] = outcome.Result.Summary.Digest()
		worst = maxExit(worst, code)
	}
	// A second pass proves the stable digests are reproducible. It runs the
	// same cases in a fresh subdirectory; only the digests are compared.
	if len(names) > 1 {
		for _, name := range names {
			second, err := pipeline.RunCase(name, root)
			if err != nil {
				fmt.Fprintf(stderr, "case %s (replay): %v\n", name, err)
				worst = maxExit(worst, pipeline.ExitInputError)
				continue
			}
			if got := second.Result.Summary.Digest(); got != digests[name] {
				fmt.Fprintf(stdout, "digest mismatch for %s: %s != %s\n", name, digests[name], got)
				worst = maxExit(worst, pipeline.ExitNotRecovered)
			}
		}
	}
	printRunDigest(stdout, names, digests)
	return worst
}

func selectCases(arg string) ([]string, error) {
	if arg == "all" {
		return pipeline.CaseNames, nil
	}
	for _, name := range pipeline.CaseNames {
		if name == arg {
			return []string{name}, nil
		}
	}
	for _, name := range pipeline.DiagnosticCases {
		if name == arg {
			return []string{name}, nil
		}
	}
	return nil, fmt.Errorf("unknown case %q (want normal, damaged, boundary, recover, unrecoverable or all)", arg)
}

func maxExit(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// printOutcome writes the acceptance shape: a header line, one row per sample
// with every traceability field, every fault, and the case digest.
func printOutcome(w *os.File, o *pipeline.CaseOutcome) {
	sum := o.Result.Summary
	fmt.Fprintf(w, "case=%s\n", o.Name)
	fmt.Fprintf(w, "summary tracks=%d samples=%d errors=%d\n", len(sum.Tracks), len(sum.Samples), sum.ErrorCount())
	for _, t := range sum.Tracks {
		fmt.Fprintf(w, "track id=%d kind=%s codec=%s timescale=%d samples=%d\n",
			t.ID, t.Kind, t.Codec, t.Timescale, t.Samples)
	}
	for _, r := range sum.Samples {
		fmt.Fprintf(w, "sample source=%s track=%d sample=%d output_index=%d input_offset=%d output_offset=%d pts_raw=%d pts_fixed=%d source_timescale=%d correction_ticks=%d output_ticks=%d byte_delta=%d sha256=%s\n",
			r.Source, r.Track, r.Sample, r.OutputIndex, r.InputOffset, r.OutputOffset,
			r.PTSRaw, r.PTSFixed, r.SourceTimescale, r.CorrectionTicks, r.OutputTicks,
			r.ByteDelta, r.SHA256)
	}
	for _, m := range sum.Mappings {
		fmt.Fprintf(w, "mapping source=%s source_track=%d target_track=%d raw_start_pts=%d fixed_start_pts=%d offset=%d\n",
			m.Source, m.SourceTrack, m.TargetTrack, m.RawStartPTS, m.FixedStartPTS, m.Offset)
	}
	for _, f := range sum.Faults {
		fmt.Fprintf(w, "fault stage=%s class=%s source=%s track=%d sample=%d %s_offset=%d message=%q\n",
			f.Stage, f.Class, f.Source, f.Track, f.Sample, f.OffsetType, f.Offset, f.Message)
	}
	fmt.Fprintf(w, "first_error=%s\n", firstError(sum))
	if o.FirstBlocked != "" {
		fmt.Fprintf(w, "first_blocked=%s reason=%q\n", o.FirstBlocked, o.BlockedReason)
	}
	fmt.Fprintf(w, "note=%s\n", o.Note)
	fmt.Fprintf(w, "passed=%t\n", o.Passed)
	fmt.Fprintf(w, "sha256=%s\n", sum.Digest())
	fmt.Fprintln(w)
}

func firstError(sum *report.Summary) string {
	if len(sum.Faults) == 0 {
		return "none"
	}
	f := sum.Faults[0]
	return fmt.Sprintf("%s/%s source=%s track=%d sample=%d %s_offset=%d",
		f.Stage, f.Class, f.Source, f.Track, f.Sample, f.OffsetType, f.Offset)
}

func printRunDigest(w *os.File, names []string, digests map[string]string) {
	parts := make([]string, 0, len(names))
	for _, n := range names {
		parts = append(parts, n+"="+digests[n])
	}
	fmt.Fprintf(w, "run_digest sha256=%s cases=%s\n", digestOfRun(names, digests), strings.Join(parts, ","))
}

func digestOfRun(names []string, digests map[string]string) string {
	h := newHash()
	for _, n := range names {
		fmt.Fprintf(h, "%s\x00%s\x00", n, digests[n])
	}
	return h.hex()
}
