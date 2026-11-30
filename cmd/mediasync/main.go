// Command mediasync is the terminal entry point for the offline media
// processing kernel. The verify subcommand generates deterministic fixtures,
// runs every scenario twice, prints stage transitions and replay evidence, and
// exits non-zero if any acceptance assertion fails.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mediasync/pipeline"
	"mediasync/store"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "verify":
		runVerify(os.Args[2:])
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: mediasync verify --dir <out-dir> --seed <int>")
}

type verifyOptions struct {
	dir  string
	seed int64
}

func parseVerifyFlags(args []string) verifyOptions {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	var opts verifyOptions
	fs.StringVar(&opts.dir, "dir", "", "working directory for generated fixtures")
	fs.Int64Var(&opts.seed, "seed", 1, "deterministic fixture seed")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	if opts.dir == "" {
		fmt.Fprintln(os.Stderr, "verify: --dir is required")
		os.Exit(2)
	}
	return opts
}

// scenarioOrder fixes output ordering for stable, comparable terminal output.
var scenarioOrder = []pipeline.Scenario{
	pipeline.ScenNormal,
	pipeline.ScenLateWrap,
	pipeline.ScenDuplicate,
	pipeline.ScenTruncated,
	pipeline.ScenMissing,
}

func runVerify(args []string) {
	opts := parseVerifyFlags(args)
	if err := os.MkdirAll(opts.dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "cannot create dir: %v\n", err)
		os.Exit(1)
	}

	fixtures, err := pipeline.GenerateFixtures(opts.dir, opts.seed)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fixture generation failed: %v\n", err)
		os.Exit(1)
	}

	cfg := pipeline.DefaultEngineConfig()
	allOK := true
	for _, sc := range scenarioOrder {
		jobDir := filepath.Join(opts.dir, string(sc))
		st, err := store.New(filepath.Join(opts.dir, "state"))
		if err != nil {
			fmt.Fprintf(os.Stderr, "store init failed: %v\n", err)
			os.Exit(1)
		}

		// First run.
		first, ferr := pipeline.Process(jobDir, sc, fixtures.RTPOrder[sc], cfg, st)
		if ferr != nil {
			fmt.Fprintf(os.Stderr, "fatal processing error: %v\n", ferr)
			os.Exit(1)
		}
		// Second run against the same inputs: duplicate outputs must not grow.
		st2, _ := store.New(filepath.Join(opts.dir, "state-rerun"))
		second, ferr := pipeline.Process(jobDir, sc, fixtures.RTPOrder[sc], cfg, st2)
		if ferr != nil {
			fmt.Fprintf(os.Stderr, "fatal rerun error: %v\n", ferr)
			os.Exit(1)
		}
		ok := assertScenario(sc, first, second)
		if !ok {
			allOK = false
		}
		printReport(sc, first, second)
	}

	fmt.Println(strings.Repeat("-", 72))
	if allOK {
		fmt.Println("RESULT: all acceptance assertions held (exit 0)")
		return
	}
	fmt.Println("RESULT: acceptance assertions FAILED")
	os.Exit(1)
}
