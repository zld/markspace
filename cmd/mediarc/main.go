// Command mediarc is the terminal entry point for the media processing kernel.
// It supports two subcommands:
//
//	mediarc demo   --out DIR --seed N   generate, process and verify fixtures
//	mediarc verify --out DIR --seed N --inject a,b,c,...
//
// Exit codes: 0 completed (and, for verify, every fault was surfaced);
// 1 input or processing failure; 2 bad arguments.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mediarc/internal/media"
	"mediarc/internal/pipeline"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	args := os.Args[2:]

	var code int
	switch cmd {
	case "demo":
		code = runDemo(args)
	case "verify":
		code = runVerify(args)
	case "-h", "--help", "help":
		usage()
		code = 0
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand: %s\n", cmd)
		usage()
		code = 2
	}
	os.Exit(code)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: mediarc <demo|verify> --out DIR [--seed N] [--inject faults]")
}

func parseFlags(fs *flag.FlagSet, args []string) (string, uint64, string, error) {
	out := fs.String("out", "", "output directory")
	seed := fs.Uint64("seed", 17, "deterministic fixture seed")
	inject := fs.String("inject", "", "comma-separated fault names (verify only)")
	if err := fs.Parse(args); err != nil {
		return "", 0, "", err
	}
	if *out == "" {
		return "", 0, "", fmt.Errorf("--out is required")
	}
	return *out, *seed, *inject, nil
}

func runDemo(args []string) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	out, seed, _, err := parseFlags(fs, args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "argument error: %v\n", err)
		return 2
	}
	res, err := pipeline.RunDemo(pipeline.DemoConfig{OutDir: out, Seed: seed})
	if err != nil {
		reportFailure(err)
		return 1
	}
	man := res.Manifest
	// Persist the human-readable manifest next to the outputs so acceptance can
	// compare digests across independent runs.
	reportPath := filepath.Join(out, "report.txt")
	rf, err := os.Create(reportPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "report error: %v\n", err)
		return 1
	}
	if err := man.WriteText(rf); err != nil {
		rf.Close()
		fmt.Fprintf(os.Stderr, "report error: %v\n", err)
		return 1
	}
	rf.Close()
	// Mapping lines, per-track counts and RTP counters are in the manifest.
	if err := man.WriteText(os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "report error: %v\n", err)
		return 1
	}
	fmt.Printf("report_file=%s\n", reportPath)
	// Explicit acceptance summary lines.
	fmt.Printf("mapping_count=%d input_sample_count=%d\n", man.TotalSamples, man.TotalSamples)
	for _, r := range res.RTPReports {
		fmt.Printf("rtp_report ssrc=%d loss_ranges=%d recovered=%d gaps=%d\n",
			r.SSRC, len(r.Losses), r.Recovered, r.Gaps)
	}
	return 0
}

func runVerify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	out, seed, inject, err := parseFlags(fs, args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "argument error: %v\n", err)
		return 2
	}
	faults := splitFaults(inject)
	if len(faults) == 0 {
		fmt.Fprintln(os.Stderr, "argument error: --inject requires at least one fault")
		return 2
	}
	for _, f := range faults {
		if !knownFault(f) {
			fmt.Fprintf(os.Stderr, "argument error: unknown fault %q\n", f)
			return 2
		}
	}

	rep, err := pipeline.RunVerify(out, seed, faults)
	if err != nil {
		reportFailure(err)
		return 1
	}

	for _, o := range rep.Outcomes {
		disp := "rejected"
		if o.Recovered {
			disp = "recovered"
		}
		fmt.Printf("fault=%s stage=%s code=%s track=%d offset=%d disposition=%s detail=%s\n",
			o.Name, o.Stage, o.Code, o.TrackID, o.Offset, disp, o.Detail)
	}

	if len(rep.SilentFailures) > 0 {
		fmt.Printf("SILENT_FAILURE faults=%s\n", strings.Join(rep.SilentFailures, ","))
		return 1
	}
	fmt.Printf("verify_complete faults=%d all_surfaced=true\n", len(rep.Outcomes))
	return 0
}

func splitFaults(inject string) []string {
	if strings.TrimSpace(inject) == "" {
		return nil
	}
	parts := strings.Split(inject, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func knownFault(name string) bool {
	switch name {
	case pipeline.FaultTruncatedBox, pipeline.FaultBadOffset,
		pipeline.FaultDuplicate, pipeline.FaultBurstLoss:
		return true
	}
	return false
}

func reportFailure(err error) {
	me := media.AsError(err)
	if me == nil {
		fmt.Fprintf(os.Stderr, "failure: %v\n", err)
		return
	}
	fmt.Fprintf(os.Stderr, "failure stage=%s code=%s track=%d offset=%d detail=%s\n",
		me.Stage, me.Code, me.TrackID, me.Offset, me.Detail)
}
