// Command mediasync checks a multi-language game dialogue delivery: raw
// bitstream structure, keyframe index agreement, subtitle/dialogue/effect
// alignment, rendered pixel statistics and PCM levels, with a crash-safe
// artifact journal. See "mediasync demo -h".
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"mediasync/internal/demo"
	"mediasync/internal/fault"
	"mediasync/internal/fixture"
)

// Exit codes are part of the contract.
const (
	exitOK          = 0
	exitAssetErrors = 2
	exitStateIssue  = 3
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return exitStateIssue
	}
	switch args[0] {
	case "demo":
		return runDemo(args[1:], stdout, stderr)
	case "version":
		fmt.Fprintln(stdout, "mediasync 1.0")
		return exitOK
	case "-h", "--help", "help":
		usage(stdout)
		return exitOK
	default:
		fmt.Fprintf(stderr, "mediasync: unknown command %q\n", args[0])
		usage(stderr)
		return exitStateIssue
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `mediasync - offline delivery checker for game dialogue assets

Usage:
  mediasync demo --seed N --work DIR [--corrupt LIST] [--crash after-artifact] [--json]

  --seed N              deterministic generator seed
  --work DIR            work directory (inputs, journal, artifacts); required
  --corrupt LIST        comma list of: truncate,index-duplicate,subtitle-offset
  --crash after-artifact simulate exiting between artifact write and journal commit
  --regenerate          rebuild fixtures even if the work directory has them
  --json                print the machine-readable summary to stdout

Exit codes: 0 success, 2 asset errors found, 3 recovery/internal state error.
`)
}

func runDemo(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		seed       = fs.Int64("seed", 17, "generator seed")
		work       = fs.String("work", "", "work directory")
		corrupt    = fs.String("corrupt", "", "comma-separated corruptions")
		crash      = fs.String("crash", "", "crash injection point")
		regenerate = fs.Bool("regenerate", false, "rebuild fixtures")
		jsonOut    = fs.Bool("json", false, "emit JSON summary")
	)
	if err := fs.Parse(args); err != nil {
		return exitStateIssue
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "mediasync: unexpected argument %q\n", fs.Arg(0))
		return exitStateIssue
	}
	if strings.TrimSpace(*work) == "" {
		fmt.Fprintln(stderr, "mediasync: --work is required")
		return exitStateIssue
	}
	corruptions, err := fixture.ParseCorruptions(*corrupt)
	if err != nil {
		fmt.Fprintf(stderr, "mediasync: %v\n", err)
		return exitStateIssue
	}
	if *crash != "" && *crash != "after-artifact" {
		fmt.Fprintf(stderr, "mediasync: unsupported --crash value %q (only after-artifact)\n", *crash)
		return exitStateIssue
	}
	if err := os.MkdirAll(*work, 0o755); err != nil {
		fmt.Fprintf(stderr, "mediasync: create work dir: %v\n", err)
		return exitStateIssue
	}

	sum, code := demo.Run(context.Background(), demo.Options{
		Seed:       *seed,
		Work:       *work,
		Corrupt:    corruptions,
		CrashAfter: *crash,
		Regenerate: *regenerate,
	})
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(sum); err != nil {
			fmt.Fprintf(stderr, "mediasync: encode summary: %v\n", err)
			return exitStateIssue
		}
		return code
	}
	printSummary(stdout, sum)
	if code == exitStateIssue && sum.ExitKind == "state-inconsistent" {
		fmt.Fprintf(stderr, "mediasync: stopping: internal state inconsistent (%d faults)\n", sum.Errors)
	}
	return code
}

// printSummary renders the terminal report in a stable order.
func printSummary(w io.Writer, s demo.Summary) {
	fmt.Fprintf(w, "task            %s\n", s.Task)
	fmt.Fprintf(w, "seed            %d\n", s.Seed)
	if len(s.Corruptions) > 0 {
		fmt.Fprintf(w, "corruptions     %s\n", strings.Join(s.Corruptions, ","))
	}
	fmt.Fprintf(w, "frames          %d\n", s.Frames)
	fmt.Fprintf(w, "keyframes       %d (interval %d tic, byte spread %d)\n", s.Keyframes, s.KeyframeIntervalTicks, s.KeyframeByteSpread)
	fmt.Fprintf(w, "scanned bytes   %d (confirmed to %d)\n", s.ScannedBytes, s.DamagedFrom)
	fmt.Fprintf(w, "video sha256    %s\n", s.SHA256)
	fmt.Fprintf(w, "pixel mean      %.3f (min %.1f max %.1f)\n", s.PixelMean, s.PixelMin, s.PixelMax)
	fmt.Fprintf(w, "pcm peak        %.2f dBFS (rms %.2f dBFS)\n", s.PeakDBFS, s.RMSDBFS)
	fmt.Fprintf(w, "dialogue rtp    %d packets, max gap %d ticks\n", s.DialogueFrames, s.RTPMaxGap)
	fmt.Fprintf(w, "alignment error %d tic (tolerance 1)\n", s.AlignmentError)
	fmt.Fprintf(w, "store           published=%d reused=%d adopted=%d duplicates=%d unrecorded=%d\n",
		s.Store.Published, s.Store.Reused, s.Store.Adopted, s.Store.Duplicates, s.Store.Unrecorded)
	fmt.Fprintf(w, "recovery        reusable=%d adoptable=%d blocked=%d; republished=%d unrecorded=%d\n",
		s.Recovery.Reusable, s.Recovery.Adoptable, s.Recovery.Blocked, s.Republished, s.Unrecorded)
	fmt.Fprintf(w, "errors          %d (warnings %d)\n", s.Errors, s.Warnings)
	if len(s.Faults) > 0 {
		fmt.Fprintln(w, "faults")
		for _, f := range sortedFaults(s.Faults) {
			fmt.Fprintf(w, "  - %s\n", f.String())
		}
	}
	fmt.Fprintf(w, "artifacts       %s\n", s.OutputDir)
	fmt.Fprintf(w, "result          %s (exit %d)\n", s.ExitKind, exitCodeFor(s))
}

func exitCodeFor(s demo.Summary) int {
	switch s.ExitKind {
	case "ok":
		return exitOK
	case "asset-errors":
		return exitAssetErrors
	default:
		return exitStateIssue
	}
}

func sortedFaults(in []fault.Fault) []fault.Fault {
	out := append([]fault.Fault(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Stage != b.Stage {
			return a.Stage < b.Stage
		}
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.TrackID != b.TrackID {
			return a.TrackID < b.TrackID
		}
		return a.Detail < b.Detail
	})
	return out
}
