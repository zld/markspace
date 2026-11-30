// Command mediasync is the offline media-processing kernel's terminal entry
// point. It generates deterministic sample media, runs the scan/align/segment
// pipeline over it and prints a JSON record describing the result.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"mediasync/internal/mserr"
	"mediasync/internal/scenario"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

// run parses arguments, executes and returns the process exit code. A clean
// run returns 0; a structured failure, usage error or interrupt returns
// non-zero.
func run(args []string) int {
	if len(args) == 0 {
		usage(os.Stderr)
		return 2
	}
	switch args[0] {
	case "demo":
		return runDemo(args[1:])
	case "sample":
		return runSample(args[1:])
	case "fixtures":
		return runFixtures(args[1:])
	case "version":
		fmt.Println("mediasync 1")
		return 0
	case "-h", "--help", "help":
		usage(os.Stdout)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		usage(os.Stderr)
		return 2
	}
}

func usage(w *os.File) {
	fmt.Fprint(w, `mediasync - offline media processing kernel

usage:
  mediasync demo   [flags]   combined acceptance run (default)
  mediasync sample [flags]   run one named failure or success sample
  mediasync fixtures [flags] write every generated sample under --out

demo flags:
  --seed N        deterministic seed (default 7)
  --out DIR       output directory (required)
  --resume        resume the alignment phase from its checkpoint
  --iterations N  repeat the timed pass N times for p95 (default 1)
  --indent        pretty-print the JSON output

sample flags:
  --scenario K    normal|loss|corrupt|overlap|drift|no-keyframe|vfr
  other flags as for demo

The demo writes generated inputs, cache and manifest under --out and prints
one JSON object to stdout. It exits 0 only when the clean alignment and the
loss recovery both succeed.
The sample command runs one named sample and exits non-zero whenever that
sample fails, so a corrupt or overlapping input is observably a failure even
though its JSON carries located diagnostics.
The fixtures command writes the wrap, drift, VFR, jitter/loss, truncated and
overlap samples under --out and prints one JSON summary line.
`)
}

// commonFlags holds flags shared by both subcommands.
type commonFlags struct {
	seed       int64
	out        string
	resume     bool
	iterations int
	indent     bool
	scenario   string
}

func bindCommon(fs *flag.FlagSet, f *commonFlags) {
	fs.Int64Var(&f.seed, "seed", 7, "deterministic seed")
	fs.StringVar(&f.out, "out", "", "output directory")
	fs.BoolVar(&f.resume, "resume", false, "resume from the checkpoint")
	fs.IntVar(&f.iterations, "iterations", 1, "repeat count for p95 timing")
	fs.BoolVar(&f.indent, "indent", false, "pretty-print JSON")
}

// installSignals arranges for an interrupt to be reported; atomic writes keep
// the checkpoint consistent regardless.
func installSignals() (stop func(), interrupted <-chan struct{}) {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		<-sigCh
		close(done)
	}()
	return func() { signal.Stop(sigCh) }, done
}

func newEncoder(indent bool) *json.Encoder {
	enc := json.NewEncoder(os.Stdout)
	if indent {
		enc.SetIndent("", "  ")
	}
	return enc
}

func runDemo(args []string) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var f commonFlags
	bindCommon(fs, &f)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if code := validateCommon(&f); code != 0 {
		return code
	}
	stop, interrupted := installSignals()
	defer stop()

	if f.resume {
		return demoResume(&f, interrupted)
	}
	res, err := scenario.Demo(scenario.Options{
		Seed: f.seed, OutDir: f.out, Iterations: f.iterations,
	})
	if res == nil {
		fmt.Fprintf(os.Stderr, "mediasync: demo: %v\n", err)
		return 1
	}
	if res.Errors == nil {
		res.Errors = []string{}
	}
	if err := newEncoder(f.indent).Encode(res); err != nil {
		fmt.Fprintf(os.Stderr, "mediasync: encode: %v\n", err)
		return 1
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "mediasync: demo failed: %v\n", err)
		return 1
	}
	return 0
}

// demoResume replays only the alignment phase from its checkpoint and verifies
// the manifest digest and duplicate count. It prints the reassembled record.
func demoResume(f *commonFlags, interrupted <-chan struct{}) int {
	alignOut := scenario.AlignDir(f.out)
	res, err := scenario.ResumeAlign(scenario.Options{
		Seed: f.seed, OutDir: alignOut,
	})
	if res == nil {
		fmt.Fprintf(os.Stderr, "mediasync: resume: %v\n", err)
		return 1
	}
	if err := newEncoder(f.indent).Encode(res); err != nil {
		fmt.Fprintf(os.Stderr, "mediasync: encode: %v\n", err)
		return 1
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "mediasync: resume failed: %v\n", err)
		return 1
	}
	return 0
}

func runSample(args []string) int {
	fs := flag.NewFlagSet("sample", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var f commonFlags
	bindCommon(fs, &f)
	fs.StringVar(&f.scenario, "scenario", "", "scenario name")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if code := validateCommon(&f); code != 0 {
		return code
	}
	kind, err := scenario.ParseKind(f.scenario)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mediasync: %v\n", err)
		return 2
	}
	stop, _ := installSignals()
	defer stop()
	res, runErr := scenario.Run(kind, scenario.Options{
		Seed: f.seed, OutDir: f.out, Resume: f.resume, Iterations: f.iterations,
	})
	if res == nil {
		fmt.Fprintf(os.Stderr, "mediasync: sample: %v\n", runErr)
		return 1
	}
	if err := newEncoder(f.indent).Encode(res); err != nil {
		fmt.Fprintf(os.Stderr, "mediasync: encode: %v\n", err)
		return 1
	}
	// A clean run exits 0. A failing run exits non-zero whether the failure
	// is designed (a corrupt sample) or not; the JSON still carries the
	// located diagnostics, so a failure sample is usable as evidence while
	// the exit code stays honest.
	if runErr != nil {
		fmt.Fprintf(os.Stderr, "mediasync: sample failed: %v\n", runErr)
		return 1
	}
	return 0
}

// validateCommon checks the shared flags and returns an exit code.
func validateCommon(f *commonFlags) int {
	if f.out == "" {
		fmt.Fprintln(os.Stderr, "mediasync: --out is required")
		return 2
	}
	if f.iterations <= 0 {
		fmt.Fprintln(os.Stderr, "mediasync: --iterations must be positive")
		return 2
	}
	return 0
}

var _ = mserr.New

// runFixtures writes every generated sample and prints a JSON summary.
func runFixtures(args []string) int {
	fs := flag.NewFlagSet("fixtures", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var f commonFlags
	bindCommon(fs, &f)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if f.out == "" {
		fmt.Fprintln(os.Stderr, "mediasync: --out is required")
		return 2
	}
	stop, _ := installSignals()
	defer stop()
	sum, err := scenario.WriteFixtures(f.out, f.seed)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mediasync: fixtures: %v\n", err)
		return 1
	}
	if err := newEncoder(f.indent).Encode(sum); err != nil {
		fmt.Fprintf(os.Stderr, "mediasync: encode: %v\n", err)
		return 1
	}
	return 0
}
