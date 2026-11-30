package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"mediaarchive"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func usage(w io.Writer) {
	fmt.Fprintln(w, `usage:
  archive demo   --seed N [--budget BYTES] [--dir PATH] [--scenario S] [--interrupt-after STAGE]
  archive resume --seed N [--budget BYTES] [--dir PATH]
  archive verify --seed N [--budget BYTES]

scenarios: normal, faults, tight (demo default: all three)
stages:    checkpoint (= scan), scan, validate, restore (--interrupt-after)
exit:      0 complete, 2 input corrupted but manifest written, 1 params/state/storage failure`)
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return archive.ExitFailure
	}
	cmd := args[0]
	if cmd == "-h" || cmd == "--help" || cmd == "help" {
		usage(stdout)
		return archive.ExitOK
	}
	if cmd != "demo" && cmd != "resume" && cmd != "verify" {
		fmt.Fprintf(stderr, "unknown command %q\n", cmd)
		usage(stderr)
		return archive.ExitFailure
	}

	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	seed := fs.Int64("seed", 7, "deterministic fixture seed")
	budget := fs.Int64("budget", 4096, "byte budget for one scenario")
	dir := fs.String("dir", "archive-state", "state directory")
	scenarioFlag := fs.String("scenario", "", "one scenario (normal|faults|tight); default: all for demo, normal for resume")
	interrupt := fs.String("interrupt-after", "", "stop after this stage's checkpoint (scan|validate|restore)")
	clockRate := fs.Uint("clock-rate", 90000, "RTP clock rate in Hz")
	wait := fs.Uint64("wait-window", 8, "RTP reorder wait window in sequence positions")
	if err := fs.Parse(args[1:]); err != nil {
		return archive.ExitFailure
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return archive.ExitFailure
	}
	if *seed < 0 {
		fmt.Fprintln(stderr, "seed must be non-negative")
		return archive.ExitFailure
	}
	if *budget < 1 {
		fmt.Fprintln(stderr, "budget must be positive")
		return archive.ExitFailure
	}
	if *clockRate == 0 {
		fmt.Fprintln(stderr, "clock rate must be positive")
		return archive.ExitFailure
	}
	if *wait == 0 {
		fmt.Fprintln(stderr, "wait window must be positive")
		return archive.ExitFailure
	}

	scenarios, ok := resolveScenarios(*scenarioFlag, cmd)
	if !ok {
		fmt.Fprintf(stderr, "unknown scenario %q\n", *scenarioFlag)
		return archive.ExitFailure
	}
	var interruptStage archive.Stage
	switch archive.Stage(*interrupt) {
	case "":
	case "checkpoint":
		// "checkpoint" is the demo's shorthand for stopping at the first
		// durable checkpoint, which is the one written by the scan stage.
		interruptStage = archive.StageScan
	case archive.StageScan, archive.StageValidate, archive.StageRestore:
		interruptStage = archive.Stage(*interrupt)
	default:
		fmt.Fprintf(stderr, "invalid --interrupt-after %q\n", *interrupt)
		return archive.ExitFailure
	}
	if cmd != "demo" && interruptStage != "" {
		fmt.Fprintln(stderr, "--interrupt-after is only valid with demo")
		return archive.ExitFailure
	}
	if cmd == "verify" {
		if err := verifyAll(*seed, *budget, uint32(*clockRate), *wait, scenarios, stdout); err != nil {
			fmt.Fprintf(stderr, "%v\n", err)
			return archive.ExitFailure
		}
		return archive.ExitOK
	}

	mode := archive.JobMode(cmd)
	cfg := archive.JobConfig{
		Dir: *dir, Seed: *seed, Budget: *budget,
		Mode: mode, Params: archive.Params{ClockRate: uint32(*clockRate), WaitWindow: *wait},
	}
	bundle, err := archive.RunBundle(cfg, scenarios, stdout, interruptStage)
	if err != nil {
		var se *archive.StateError
		if errors.As(err, &se) {
			fmt.Fprintf(stderr, "state error: %v\n", se)
		} else {
			fmt.Fprintf(stderr, "error: %v\n", err)
		}
		return archive.ExitFailure
	}
	fmt.Fprint(stdout, archive.BundleSummary(bundle, cfg, string(mode)))
	return bundle.Code
}

func verifyAll(seed, budget int64, clockRate uint32, wait uint64, scenarios []archive.Scenario, stdout io.Writer) error {
	p := archive.Params{ClockRate: clockRate, WaitWindow: wait, Budget: budget}.Normalized()
	for _, sc := range scenarios {
		files := archive.ScenarioFiles(seed, sc)
		if err := archive.ValidateInputs(files); err != nil {
			return err
		}
		a := archive.ScanInputs(files, p)
		a.Validate()
		fmt.Fprintf(stdout, "scenario %-6s media=%d rtp=%d anomalies=%d packets=%d bursts=%d\n",
			sc, len(files.Media), len(files.RTP), len(a.AllAnomalies()), a.RTPStats.Received, a.RTPStats.Bursts)
	}
	return nil
}

// resolveScenarios expands the command and flag into a deterministic list.
func resolveScenarios(flagValue, cmd string) ([]archive.Scenario, bool) {
	if flagValue != "" {
		sc := archive.Scenario(flagValue)
		for _, known := range archive.AllScenarios {
			if sc == known {
				return []archive.Scenario{sc}, true
			}
		}
		return nil, false
	}
	if cmd == "resume" {
		return archive.AllScenarios, true
	}
	return archive.AllScenarios, true
}
