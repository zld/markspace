// Command mediavault is the terminal acceptance entry point. It has no
// GUI dependencies: every capability is driven by flags and printed to
// stdout/stderr. Subcommands:
//
//	mediavault demo   --work DIR [--seed N] [--workers N] [--budget-blocks N]
//	                    [--interrupt-after N] [--corrupt KIND]
//	mediavault resume --work DIR [--workers N]
//
// Exit codes: 0 complete, 2 corrupt input, 3 resumable interruption,
// any other non-zero value an unrecoverable error.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"mediavault/internal/app"
	"mediavault/internal/fixture"
)

func main() {
	// SIGINT/SIGTERM cancels the run; the kernel then keeps only
	// validated, atomically committed blocks and writes a checkpoint.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if len(os.Args) < 2 {
		usage()
		os.Exit(app.ExitFatal)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	switch cmd {
	case "demo":
		os.Exit(runDemo(ctx, args))
	case "resume":
		os.Exit(runResume(ctx, args))
	case "-h", "--help", "help":
		usage()
		os.Exit(app.ExitOK)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", cmd)
		usage()
		os.Exit(app.ExitFatal)
	}
}

type commonFlags struct {
	work           string
	workers        int
	queueCap       int
	budgetBlocks   int
	interruptAfter int
	volumeTarget   int64
	seed           int64
	corrupt        string
}

func parseCommon(args []string, isDemo bool) (commonFlags, error) {
	fs := flag.NewFlagSet("mediavault", flag.ContinueOnError)
	c := commonFlags{workers: 2, queueCap: 8, seed: 7}
	fs.StringVar(&c.work, "work", "", "working directory (required)")
	fs.IntVar(&c.workers, "workers", 2, "bounded worker count")
	fs.IntVar(&c.queueCap, "queue-cap", 8, "bounded job queue capacity")
	fs.IntVar(&c.budgetBlocks, "budget-blocks", 0, "max blocks committed this run (0 = all)")
	fs.IntVar(&c.interruptAfter, "interrupt-after", 0, "stop after N blocks and checkpoint")
	fs.Int64Var(&c.volumeTarget, "volume-target-bytes", 0, "advisory output volume target; overshoot is reported, never enforced by dropping blocks")
	fs.Int64Var(&c.seed, "seed", 7, "deterministic fixture seed")
	fs.StringVar(&c.corrupt, "corrupt", "", "corruption to inject: partial-frame|truncated-header|bad-chunk-length")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if c.work == "" {
		return c, fmt.Errorf("--work is required")
	}
	if c.workers <= 0 || c.queueCap <= 0 {
		return c, fmt.Errorf("--workers and --queue-cap must be positive")
	}
	return c, nil
}

// blockFramesFlag keeps the block size fixed for the demo material.
func blockFramesFlag() int { return 1024 }

func runDemo(ctx context.Context, args []string) int {
	c, err := parseCommon(args, true)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return app.ExitFatal
	}
	spec := fixture.DefaultSpec(c.seed)
	cfg := app.Config{
		WorkDir: c.work, Workers: c.workers, QueueCap: c.queueCap,
		BudgetBlocks: c.budgetBlocks, InterruptAfter: c.interruptAfter,
		BlockFrames: blockFramesFlag(), VolumeTargetBytes: c.volumeTarget,
	}
	outcome := app.RunContext(ctx, cfg, spec, c.corrupt)
	return emit(outcome)
}

func runResume(ctx context.Context, args []string) int {
	c, err := parseCommon(args, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return app.ExitFatal
	}
	cfg := app.Config{
		WorkDir: c.work, Workers: c.workers, QueueCap: c.queueCap,
		BudgetBlocks: c.budgetBlocks, BlockFrames: blockFramesFlag(),
	}
	// Resume ignores injected corruption and interrupt flags.
	outcome := app.ResumeContext(ctx, cfg, fixture.DefaultSpec(c.seed).SampleID)
	return emit(outcome)
}

func emit(o app.RunOutcome) int {
	if o.Report != nil {
		if err := o.Report.Render(os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return app.ExitFatal
		}
	}
	if o.FirstError != nil {
		fmt.Fprintf(os.Stderr, "first_failure code=%s byte_offset=%s\n",
			o.FirstError.Code, strconv.FormatInt(o.FirstError.Offset, 10))
	}
	switch o.ExitCode {
	case app.ExitOK:
		fmt.Println("status=complete")
	case app.ExitInterrupted:
		fmt.Println("status=interrupted checkpoint=saved")
	case app.ExitCorruptInput:
		fmt.Println("status=corrupt-input")
	default:
		fmt.Println("status=fatal")
	}
	return o.ExitCode
}

func usage() {
	fmt.Fprint(os.Stderr, `mediavault — PCM/WAV ingest, fingerprint dedup and resumable archive

Usage:
  mediavault demo   --work DIR [--seed N] [--workers N] [--queue-cap N]
                    [--budget-blocks N] [--interrupt-after N] [--corrupt KIND]
  mediavault resume --work DIR [--workers N] [--queue-cap N]

Exit codes: 0 complete, 2 corrupt input, 3 resumable interruption, 1 fatal
`)
}
