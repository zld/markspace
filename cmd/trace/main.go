// Command trace reconstructs media processing state offline from self-generated
// MXF KLV, MP4, event and RTP fixtures. It is a terminal-only tool: all input
// is generated in memory and all output is printed to stdout/stderr.
package main

import (
	"flag"
	"fmt"
	"os"

	"mediatrace/internal/fixture"
	"mediatrace/internal/ingest"
	"mediatrace/internal/planner"
	"mediatrace/internal/rebuild"
	"mediatrace/internal/report"
	"mediatrace/internal/validate"
	"mediatrace/internal/worker"
)

// Exit codes follow the documented contract.
const (
	exitOK       = 0
	exitFailure  = 1 // input damage that cannot be recovered or validation fail
	exitUsage    = 2 // bad command-line parameters
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage(os.Stderr)
		return exitUsage
	}
	switch args[0] {
	case "rebuild":
		return runRebuild(args[1:])
	case "-h", "--help", "help":
		usage(os.Stdout)
		return exitOK
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		usage(os.Stderr)
		return exitUsage
	}
}

func runRebuild(args []string) int {
	fs := flag.NewFlagSet("rebuild", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fixtureName := fs.String("fixture", "", "built-in fixture: normal|damaged|boundary|recovery")
	budget := fs.Int64("budget", 0, "hard delivery budget in bytes (required, > 0)")
	colorPolicy := fs.String("color-policy", "", "color source on conflict: mxf|mp4 (required when conflicting)")
	workers := fs.Int("workers", 1, "worker pool concurrency (1..32)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}

	// Parameter validation.
	if *fixtureName == "" {
		fmt.Fprintln(os.Stderr, "parameter error: --fixture is required")
		return exitUsage
	}
	b := fixture.Build(*fixtureName)
	if b == nil {
		fmt.Fprintf(os.Stderr, "parameter error: unknown fixture %q (valid: %v)\n",
			*fixtureName, fixture.Names())
		return exitUsage
	}
	if *budget <= 0 {
		fmt.Fprintln(os.Stderr, "parameter error: --budget must be > 0")
		return exitUsage
	}
	if *workers < 1 || *workers > ingest.MaxWorkers {
		fmt.Fprintf(os.Stderr, "parameter error: --workers must be in [1,%d]\n", ingest.MaxWorkers)
		return exitUsage
	}
	policy, errCode := parsePolicy(*colorPolicy)
	if errCode != exitOK {
		fmt.Fprintf(os.Stderr, "parameter error: --color-policy must be %q or %q when supplied\n",
			ingest.SourceMXF, ingest.SourceMP4)
		return exitUsage
	}

	// Ingest. Parsers recover from damage; only structural stream rejection
	// (bad magic, oversized file) returns a hard input error.
	mxf, err := ingest.ParseMXF(b.MXF)
	if err != nil {
		fmt.Fprintf(os.Stderr, "input failure: mxf: %v\n", err)
		return exitFailure
	}
	mp4, err := ingest.ParseMP4(b.MP4)
	if err != nil {
		fmt.Fprintf(os.Stderr, "input failure: mp4: %v\n", err)
		return exitFailure
	}
	ev, err := ingest.ParseEvents(b.Events)
	if err != nil {
		fmt.Fprintf(os.Stderr, "input failure: events: %v\n", err)
		return exitFailure
	}
	rt, err := ingest.ParseRTP(b.RTP)
	if err != nil {
		fmt.Fprintf(os.Stderr, "input failure: rtp: %v\n", err)
		return exitFailure
	}

	in := rebuild.Input{MXF: mxf, MP4: mp4, Events: ev, RTP: rt, ColorPolicy: policy}
	st := rebuild.Build(in)
	metrics := rebuild.CountMetrics(in, st)
	plan := planner.Choose(planner.CandidatesFromState(st, metrics), *budget, planner.DefaultGate())
	res := worker.Run(st, &plan, *workers)
	verdict := validate.Check(st, metrics, &plan, res)

	if _, err := report.WriteText(os.Stdout, st, metrics, &plan, res, verdict, *fixtureName); err != nil {
		fmt.Fprintf(os.Stderr, "report failure: %v\n", err)
		return exitFailure
	}
	if !verdict.Passed {
		return exitFailure
	}
	return exitOK
}

func parsePolicy(s string) (ingest.Source, int) {
	switch ingest.Source(s) {
	case "":
		return "", exitOK // omitted: conflicts become ambiguous by design
	case ingest.SourceMXF, ingest.SourceMP4:
		return ingest.Source(s), exitOK
	default:
		return "", exitUsage
	}
}

func usage(w *os.File) {
	fmt.Fprintf(w, "usage: trace rebuild --fixture <name> --budget <bytes> "+
		"[--color-policy mxf|mp4] [--workers N]\n")
	fmt.Fprintf(w, "fixtures: %v\n", fixture.Names())
	fmt.Fprintln(w, "exit codes: 0=validation passed, 1=input/validation failure, 2=parameter error")
}
