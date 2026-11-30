// mediapack is the acceptance adapter for the media processing kernel.
// It is a pure terminal tool: demo generates self-contained sample inputs
// and runs the pipeline, resume continues an interrupted export from its
// checkpoints, and verify cross-checks artifacts against the manifest.
//
// Exit codes: 0 ok, 1 general failure, 2 corrupt input, 3 verify failure.
package main

import (
	"flag"
	"fmt"
	"os"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) < 1 {
		usage()
		return 1
	}
	switch args[0] {
	case "demo":
		fs := flag.NewFlagSet("demo", flag.ContinueOnError)
		out := fs.String("out", "", "output directory")
		seed := fs.Uint64("seed", 1, "deterministic seed")
		interrupt := fs.Int("interrupt-after", 0, "interrupt after N layer-segments (0 = run to completion)")
		corrupt := fs.String("corrupt", "", "corrupt generated input (e.g. mxf-klv-length)")
		if err := fs.Parse(args[1:]); err != nil {
			return 1
		}
		if *out == "" {
			fmt.Fprintln(os.Stderr, "demo: --out is required")
			return 1
		}
		return cmdDemo(Config{Dir: *out, Seed: *seed, InterruptAfter: *interrupt, Corrupt: *corrupt})
	case "resume":
		fs := flag.NewFlagSet("resume", flag.ContinueOnError)
		dir := fs.String("dir", "", "output directory of an interrupted demo")
		if err := fs.Parse(args[1:]); err != nil {
			return 1
		}
		if *dir == "" {
			fmt.Fprintln(os.Stderr, "resume: --dir is required")
			return 1
		}
		return cmdResume(*dir)
	case "verify":
		fs := flag.NewFlagSet("verify", flag.ContinueOnError)
		dir := fs.String("dir", "", "output directory to verify")
		repeat := fs.Int("repeat", 1, "repeat verification N times and compare runs")
		if err := fs.Parse(args[1:]); err != nil {
			return 1
		}
		if *dir == "" {
			fmt.Fprintln(os.Stderr, "verify: --dir is required")
			return 1
		}
		return cmdVerify(*dir, *repeat)
	default:
		usage()
		return 1
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  mediapack demo   --out DIR [--seed N] [--interrupt-after N] [--corrupt MODE]
  mediapack resume --dir DIR
  mediapack verify --dir DIR [--repeat N]`)
}
