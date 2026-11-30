// Command archive-lab is the terminal acceptance entry point for the local
// media archive recovery lab. It generates synthetic fixtures, scans local
// HLS/DASH inputs into content-addressed indexes, plans constrained
// transformations and streams them into auditable JSON reports.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"archive-lab/internal/fixture"
)

// Exit codes follow the acceptance contract.
const (
	exitOK       = 0
	exitUsage    = 1
	exitDamaged  = 2
	exitInternal = 3
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return exitUsage
	}
	switch args[0] {
	case "fixture":
		return cmdFixture(args[1:])
	case "run":
		return cmdRun(args[1:])
	case "recover":
		return cmdRecover(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		usage()
		return exitUsage
	}
}

func usage() {
	fmt.Fprintln(os.Stderr,
		"usage:\n"+
			"  archive-lab fixture --dir <dir>\n"+
			"  archive-lab run --input <manifest> [--state-dir <dir>] --target-bps N "+
			"--max-bps N --min-psnr F --budget-ms N\n"+
			"  archive-lab recover --workdir <dir> [same quality flags]")
}

func cmdFixture(args []string) int {
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	dir := fs.String("dir", "", "output directory for generated cases")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *dir == "" {
		fmt.Fprintln(os.Stderr, "fixture requires --dir")
		return exitUsage
	}
	roots, err := fixture.Generate(*dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fixture generation failed: %v\n", err)
		return exitInternal
	}
	out := map[string]string{"generated": *dir, "scenarios": filepath.Join(*dir)}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
	_ = enc.Encode(roots)
	return exitOK
}

func cmdRun(args []string) int {
	opts, err := parseRunFlags(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "argument error: %v\n", err)
		return exitUsage
	}
	report, _, runErr := pipeline(context.Background(), opts)
	if runErr != nil {
		return emitError(runErr)
	}
	return emitReport(report)
}

// cmdRecover runs the same path through the normal, replace and metadata
// stages, modelling the same-path replacement workflow. Each stage copies a
// scenario tree over the fixed workdir so the manifest path never changes.
func cmdRecover(args []string) int {
	fs := flag.NewFlagSet("recover", flag.ContinueOnError)
	workdir := fs.String("workdir", "", "fixed working directory reused across stages")
	var common commonFlags
	bindCommonFlags(fs, &common)
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *workdir == "" {
		fmt.Fprintln(os.Stderr, "recover requires --workdir")
		return exitUsage
	}
	stages := []string{fixture.DirNormal, fixture.DirReplace, fixture.DirMetadata, fixture.DirUnchanged}
	for _, stage := range stages {
		if err := copyTree(filepath.Join(fixtureRoot(args), stage), *workdir); err != nil {
			fmt.Fprintf(os.Stderr, "stage %s setup failed: %v\n", stage, err)
			return exitInternal
		}
		opts, err := common.toOptions(filepath.Join(*workdir, fixture.PlaylistName))
		if err != nil {
			fmt.Fprintf(os.Stderr, "argument error: %v\n", err)
			return exitUsage
		}
		report, _, runErr := pipeline(context.Background(), opts)
		if runErr != nil {
			return emitError(runErr)
		}
		fmt.Printf("stage=%s\n", stage)
		if code := emitReport(report); code != exitOK {
			return code
		}
	}
	return exitOK
}

func emitReport(report any) int {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		fmt.Fprintf(os.Stderr, "failed to encode report: %v\n", err)
		return exitInternal
	}
	return exitOK
}

func emitError(err error) int {
	loc, ok := isLocatableErr(err)
	payload := map[string]string{"error": err.Error()}
	if ok {
		payload["location"] = loc
	}
	enc := json.NewEncoder(os.Stderr)
	enc.SetIndent("", "  ")
	_ = enc.Encode(payload)
	if ok {
		return exitDamaged
	}
	return exitInternal
}
