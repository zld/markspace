// Command continuity is the terminal adapter for the local media
// continuity kernel. The "verify" subcommand runs a resumable switch
// correction over a directory of timestamped MP4/MOV segments and prints
// a deterministic JSON report.
//
// Exit codes: 0 success, 2 invalid arguments/limits, 1 any processing
// failure (bad or truncated containers, tool errors, cancellation).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"continuity/internal/fault"
	"continuity/internal/merge"
	"continuity/internal/pipeline"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		printUsage()
		return 2
	}
	switch args[0] {
	case "verify":
		return runVerify(args[1:])
	case "-h", "--help", "help":
		printUsage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", args[0])
		printUsage()
		return 2
	}
}

type verifyFlags struct {
	input      string
	out        string
	targetKbps int
	workers    int
	caseName   string
	resume     bool
	overlap    string
}

func parseVerifyFlags(args []string) (verifyFlags, error) {
	f := verifyFlags{targetKbps: 800, workers: 4, overlap: string(merge.OverlapCrop)}
	for i := 0; i < len(args); i++ {
		a := args[i]
		need := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("flag %s requires a value", a)
			}
			i++
			return args[i], nil
		}
		switch a {
		case "--input":
			v, err := need()
			if err != nil {
				return f, err
			}
			f.input = v
		case "--out":
			v, err := need()
			if err != nil {
				return f, err
			}
			f.out = v
		case "--target-kbps":
			v, err := need()
			if err != nil {
				return f, err
			}
			n, err := parseInt(v)
			if err != nil {
				return f, fmt.Errorf("--target-kbps: %w", err)
			}
			f.targetKbps = n
		case "--workers":
			v, err := need()
			if err != nil {
				return f, err
			}
			n, err := parseInt(v)
			if err != nil {
				return f, fmt.Errorf("--workers: %w", err)
			}
			f.workers = n
		case "--case":
			v, err := need()
			if err != nil {
				return f, err
			}
			f.caseName = v
		case "--resume":
			f.resume = true
		case "--overlap":
			v, err := need()
			if err != nil {
				return f, err
			}
			f.overlap = v
		default:
			return f, fmt.Errorf("unknown flag %q", a)
		}
	}
	return f, nil
}

func runVerify(args []string) int {
	flags, err := parseVerifyFlags(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "argument error:", err)
		return 2
	}
	if flags.input == "" || flags.out == "" {
		fmt.Fprintln(os.Stderr, "argument error: --input and --out are required")
		return 2
	}
	switch flags.caseName {
	case "", "truncated", "replace":
	default:
		fmt.Fprintf(os.Stderr, "argument error: unknown --case %q\n", flags.caseName)
		return 2
	}
	policy := merge.OverlapPolicy(flags.overlap)
	if policy != merge.OverlapCrop && policy != merge.OverlapPreferBackup {
		fmt.Fprintf(os.Stderr, "argument error: unknown --overlap %q\n", flags.overlap)
		return 2
	}

	// The replace case mutates the segment before the run so a resumed
	// job observes a new fingerprint at the same path.
	if flags.caseName == "replace" {
		if err := prepareReplaceCase(flags); err != nil {
			fmt.Fprintln(os.Stderr, "replace case:", err)
			return 1
		}
	}
	inputDir := flags.input
	if flags.caseName == "truncated" {
		dir, err := prepareTruncatedCase(flags)
		if err != nil {
			fmt.Fprintln(os.Stderr, "truncated case:", err)
			return 1
		}
		inputDir = dir
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg := pipeline.Config{
		InputDir:   inputDir,
		OutDir:     flags.out,
		TargetKbps: flags.targetKbps,
		Workers:    flags.workers,
		Overlap:    policy,
		Codec:      "h264",
		Resume:     flags.resume,
	}
	metrics, err := pipeline.Run(ctx, cfg, pipeline.NewFFmpegRenderer())
	if err != nil {
		code := fault.CodeOf(err)
		printError(err)
		if code == fault.CodeArg || code == fault.CodeLimit || code == fault.CodeUntrusted {
			return 2
		}
		return 1
	}

	raw, err := json.MarshalIndent(metrics, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "report encode:", err)
		return 1
	}
	fmt.Println(string(raw))
	return 0
}

func printUsage() {
	fmt.Fprintln(os.Stderr, `continuity verify --input DIR --out DIR [flags]

Flags:
  --target-kbps N   target video bitrate in kbps (default 800)
  --workers N       bounded worker count (default 4, max 16)
  --case NAME       optional fixture case: truncated | replace
  --resume          resume a previous run after fingerprint validation
  --overlap POLICY  crop (default) | prefer_backup`)
}
