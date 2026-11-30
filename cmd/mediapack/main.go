// Command mediapack drives the reusable CMAF/fMP4 verification and recovery
// library. It contains no parsing or packaging logic itself: it only parses
// terminal arguments, calls internal.RunDemo and prints the acceptance JSON.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"mediapack/internal"
	"mediapack/internal/fixture"
)

func main() {
	start := time.Now()
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "demo":
		code := runDemo(os.Args[2:], start)
		os.Exit(code)
	case "-h", "--help", "help":
		usage()
		os.Exit(0)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func runDemo(args []string, start time.Time) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	seed := fs.Int64("seed", 1, "deterministic fixture seed")
	rangeFlag := fs.String("range", "0:120", "media time range as from:to milliseconds")
	repsFlag := fs.String("representations", "low,high", "comma-separated representation names")
	injectFlag := fs.String("inject", "", "comma-separated faults: gap,tfdt-backstep,truncated,checksum")
	interruptFlag := fs.String("interrupt-after", "", "interrupt as rep:count, e.g. high:2")
	resume := fs.Bool("resume", false, "resume from per-representation verified boundaries")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	from, to, err := parseRange(*rangeFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bad --range: %v\n", err)
		return 2
	}
	cfg := internal.DemoConfig{
		Seed: *seed, RangeMs: to - from,
		Representations: splitCSV(*repsFlag),
		Inject:          parseInject(*injectFlag),
		Resume:          *resume, MetadataVer: "v1",
	}
	if *interruptFlag != "" {
		rep, count, ierr := parseInterrupt(*interruptFlag)
		if ierr != nil {
			fmt.Fprintf(os.Stderr, "bad --interrupt-after: %v\n", ierr)
			return 2
		}
		cfg.InterruptRep = rep
		cfg.InterruptAfter = count
	}

	summary, _, runErr := internal.RunDemo(cfg)
	elapsed := time.Since(start)

	raw, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "summary encode failed: %v\n", err)
		return 2
	}
	fmt.Println(string(raw))
	fmt.Fprintf(os.Stderr, "elapsed=%s\n", elapsed)
	if runErr != nil {
		fmt.Fprintf(os.Stderr, "result: %v\n", runErr)
		return summary.ExitCode
	}
	return 0
}

func parseRange(v string) (int64, int64, error) {
	parts := strings.Split(v, ":")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("want from:to, got %q", v)
	}
	from, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, 0, err
	}
	to, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return 0, 0, err
	}
	if to <= from {
		return 0, 0, fmt.Errorf("range end must exceed start")
	}
	return from, to, nil
}

func splitCSV(v string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseInject(v string) []fixture.FaultKind {
	names := splitCSV(v)
	out := make([]fixture.FaultKind, 0, len(names))
	for _, n := range names {
		out = append(out, fixture.FaultKind(n))
	}
	return out
}

func parseInterrupt(v string) (string, int, error) {
	parts := strings.Split(v, ":")
	if len(parts) != 2 {
		return "", 0, fmt.Errorf("want rep:count, got %q", v)
	}
	count, err := strconv.Atoi(parts[1])
	if err != nil {
		return "", 0, err
	}
	if count < 0 {
		return "", 0, fmt.Errorf("count must be non-negative")
	}
	return strings.TrimSpace(parts[0]), count, nil
}

func usage() {
	fmt.Fprint(os.Stderr, `mediapack - local CMAF/fMP4 verification and recovery demo

usage:
  mediapack demo [flags]

flags:
  --seed int                 deterministic fixture seed (default 1)
  --range from:to            media range in milliseconds (default 0:120)
  --representations low,high representations to generate
  --inject a,b,c             faults: gap,tfdt-backstep,truncated,checksum
  --interrupt-after rep:n    stop after n segments of rep, then resume
  --resume                   resume from per-representation verified boundaries

exit codes:
  0  recovery and cross-representation verification passed
  1  input or boundary verification failed
  2  bad command-line arguments
`)
}
