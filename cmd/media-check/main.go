// Command media-check is the terminal acceptance entry point.
//
// Usage:
//
//	media-check demo --workdir DIR [--codecs h264,h265,av1] [--corrupt-offset 37]
//	                 [--interrupt-after migrate-1] [--recover]
//	                 [--budget-ms N] [--no-measure] [--no-fixture]
//
// Exit status is 0 on success, 2 on input or validation failure, and 3 when
// processing was interrupted.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"media-check/internal/fault"
	"media-check/internal/pipeline"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage())
		return fault.ExitInput
	}
	switch args[0] {
	case "demo":
		return runDemo(args[1:], stdout, stderr)
	case "probe":
		return runProbe(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprintln(stdout, usage())
		return fault.ExitOK
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n%s\n", args[0], usage())
		return fault.ExitInput
	}
}

func usage() string {
	return `media-check - local media release kernel

commands:
  demo   generate fixtures, validate codecs, migrate, publish and recover
  probe  parse one raw stream and report the first failing byte offset

flags:
  --workdir DIR          working directory (required)
  --codecs LIST          comma list of h264,h265,av1 (default all three)
  --corrupt-offset N     first byte offset to corrupt (default 37)
  --interrupt-after S    stop after migration stage S (e.g. migrate-1)
  --recover              recover from an interrupted migration
  --budget-ms N          processing budget in milliseconds
  --target-bytes N       size target used only after quality passes
  --no-measure           skip offscreen FFmpeg measurement
  --no-fixture           reuse fixtures already present in the workdir
  --width N --height N --rate N --seconds F   fixture geometry

probe flags:
  --path FILE --codec h264|h265|av1 [--max-bytes N]

exit codes: 0 success, 2 input/validation error, 3 interrupted`
}

func runDemo(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	fs.SetOutput(stderr)
	workdir := fs.String("workdir", "", "working directory")
	codecs := fs.String("codecs", "h264,h265,av1", "comma list of codecs")
	corruptOffset := fs.Int64("corrupt-offset", 37, "first byte offset to corrupt")
	interruptAfter := fs.String("interrupt-after", "", "stop after this migration stage")
	recoverFlag := fs.Bool("recover", false, "recover from an interrupted migration")
	budgetMS := fs.Int64("budget-ms", 0, "processing budget in milliseconds")
	targetBytes := fs.Int64("target-bytes", 0, "size target")
	noMeasure := fs.Bool("no-measure", false, "skip offscreen measurement")
	noFixture := fs.Bool("no-fixture", false, "reuse existing fixtures")
	width := fs.Int("width", 0, "fixture width")
	height := fs.Int("height", 0, "fixture height")
	rate := fs.Int("rate", 0, "fixture frame rate")
	seconds := fs.Float64("seconds", 0, "fixture duration in seconds")
	if err := fs.Parse(args); err != nil {
		return fault.ExitInput
	}
	if *workdir == "" {
		fmt.Fprintln(stderr, "error: --workdir is required")
		return fault.ExitInput
	}
	var names []string
	for _, c := range strings.Split(*codecs, ",") {
		c = strings.TrimSpace(c)
		if c != "" {
			names = append(names, c)
		}
	}
	if len(names) == 0 {
		fmt.Fprintln(stderr, "error: at least one codec is required")
		return fault.ExitInput
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	verbose := func(msg string) { fmt.Fprintf(stdout, "  · %s\n", msg) }
	res, err := pipeline.Run(ctx, pipeline.Options{
		Workdir:        *workdir,
		Codecs:         names,
		CorruptAt:      *corruptOffset,
		InterruptAfter: *interruptAfter,
		Recover:        *recoverFlag,
		BudgetMS:       *budgetMS,
		TargetBytes:    *targetBytes,
		Measure:        !*noMeasure,
		SkipFixture:    *noFixture,
		FixtureWidth:   *width,
		FixtureHeight:  *height,
		FixtureRate:    *rate,
		FixtureSeconds: *seconds,
		Progress:       verbose,
	})
	if err != nil {
		printFailure(stdout, stderr, res, err)
		return fault.ExitCode(err)
	}
	printSuccess(stdout, res)
	return fault.ExitOK
}

// runProbe validates one raw stream and reports the first failing byte.
func runProbe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("path", "", "raw stream to parse")
	codecName := fs.String("codec", "", "h264, h265 or av1")
	maxBytes := fs.Int64("max-bytes", 0, "size limit in bytes")
	if err := fs.Parse(args); err != nil {
		return fault.ExitInput
	}
	if *path == "" || *codecName == "" {
		fmt.Fprintln(stderr, "error: --path and --codec are required")
		return fault.ExitInput
	}
	report, err := pipeline.ProbeFile(*path, *codecName, *maxBytes)
	if err != nil {
		fmt.Fprintf(stderr, "probe failed: %v\n", err)
		return fault.ExitCode(err)
	}
	fmt.Fprintf(stdout, "probe codec=%s bytes=%d units=%d keyframes=%d\n",
		report.Codec, report.Size, report.Units, report.Keyframes)
	if report.Err != nil {
		fmt.Fprintf(stdout, "probe first-failure offset=%d code=%s %s\n",
			report.Offset, report.Code, report.Detail)
		return fault.ExitInput
	}
	fmt.Fprintln(stdout, "probe RESULT: OK")
	return fault.ExitOK
}

func printFailure(stdout, stderr io.Writer, res *pipeline.Result, err error) {
	fmt.Fprintln(stdout, "RESULT: FAILED")
	if res != nil {
		for _, c := range res.Codecs {
			fmt.Fprintln(stdout, c.FormatCodec())
		}
		if res.CorruptAt >= 0 {
			for _, c := range res.Codecs {
				if c.Corrupt != nil {
					fmt.Fprintf(stdout, "[%v] corrupt offset=%d code=%s\n",
						c.Codec, c.Corrupt.Offset, c.Corrupt.Code)
				}
			}
		}
		if res.Migration != nil {
			m := res.Migration
			fmt.Fprintf(stdout, "migration stages=%v interrupted=%v old-intact=%v old-version=v%d recovered=%v active-versions=%d\n",
				m.Stages, m.Interrupted, m.OldIntact, m.OldVersion, m.Recovered, m.ActiveCount)
		}
	}
	fe, ok := fault.From(err)
	if ok && fe.Offset >= 0 {
		fmt.Fprintf(stderr, "error: %s offset=%d %s\n", fe.Code, fe.Offset, fe.Detail)
	} else if ok {
		fmt.Fprintf(stderr, "error: %s %s\n", fe.Code, fe.Detail)
	} else {
		fmt.Fprintf(stderr, "error: %v\n", err)
	}
}

func printSuccess(stdout io.Writer, res *pipeline.Result) {
	fmt.Fprintln(stdout, "media-check demo")
	fmt.Fprintf(stdout, "codecs: %d\n", len(res.Codecs))
	fmt.Fprintln(stdout, strings.Repeat("-", 72))
	for _, c := range res.Codecs {
		fmt.Fprintln(stdout, c.FormatCodec())
		fmt.Fprintln(stdout, strings.Repeat("-", 72))
	}
	if res.Migration != nil {
		m := res.Migration
		fmt.Fprintf(stdout, "migration stages=%v interrupted=%v old-intact=%v old-version=v%d recovered=%v new-version=v%d active-versions=%d active=%s\n",
			m.Stages, m.Interrupted, m.OldIntact, m.OldVersion, m.Recovered, m.NewVersion, m.ActiveCount, m.Active)
	}
	fmt.Fprintf(stdout, "policy %s\n", res.Policy)
	fmt.Fprintf(stdout, "published active=%s elapsed=%s\n", res.Published, res.Elapsed)
	fmt.Fprintln(stdout, "RESULT: OK")
}
