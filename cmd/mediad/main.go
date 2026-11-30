// Command mediad is the acceptance entry point for the incremental media
// processing pipeline. It generates deterministic local HLS/DASH + fMP4 +
// RTP fixtures, runs (or resumes) the durable task pipeline and prints the
// required metrics as key=value lines.
//
// Exit codes: 0 success, 2 corrupt input, 3 task/storage error,
// 4 simulated interruption (the task stays resumable).
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mediad/internal/errorsx"
	"mediad/internal/fixture"
	"mediad/internal/index"
	"mediad/internal/manifest"
	"mediad/internal/task"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(task.ExitTaskFail)
	}
	switch os.Args[1] {
	case "demo":
		os.Exit(runDemo(os.Args[2:]))
	case "help", "-h", "--help":
		usage()
		os.Exit(task.ExitOK)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage()
		os.Exit(task.ExitTaskFail)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `mediad - incremental media processing pipeline

usage:
  mediad demo --work DIR [--seed N] [--case NAME] [--format hls|dash]
              [--interrupt-after STAGE] [--resume]

cases: truncated-box | time-regress | partial-manifest | duplicate-rtp
stages: parse | index | merge | metrics
` )
}

type demoFlags struct {
	work           string
	seed           int64
	caseName       string
	format         string
	interruptAfter string
	resume         bool
}

func parseDemoFlags(args []string) (demoFlags, error) {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	var d demoFlags
	fs.StringVar(&d.work, "work", "", "workspace directory (generated inputs + db)")
	fs.Int64Var(&d.seed, "seed", 7, "deterministic fixture seed")
	fs.StringVar(&d.caseName, "case", "", "corruption case to inject")
	fs.StringVar(&d.format, "format", "hls", "manifest format: hls or dash")
	fs.StringVar(&d.interruptAfter, "interrupt-after", "", "simulate crash after stage")
	fs.BoolVar(&d.resume, "resume", false, "resume an interrupted workspace")
	if err := fs.Parse(args); err != nil {
		return d, err
	}
	if d.work == "" {
		return d, fmt.Errorf("--work is required")
	}
	if d.format != "hls" && d.format != "dash" {
		return d, fmt.Errorf("--format must be hls or dash")
	}
	switch d.caseName {
	case "", "truncated-box", "time-regress", "partial-manifest", "duplicate-rtp":
	default:
		return d, fmt.Errorf("unknown --case %q", d.caseName)
	}
	switch d.interruptAfter {
	case "", task.StageParse, task.StageIndex, task.StageMerge, task.StageMetrics:
	default:
		return d, fmt.Errorf("unknown --interrupt-after %q", d.interruptAfter)
	}
	return d, nil
}

func runDemo(args []string) int {
	d, err := parseDemoFlags(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "argument error:", err)
		return task.ExitTaskFail
	}
	engine, err := task.NewEngine(d.work)
	if err != nil {
		fmt.Fprintln(os.Stderr, "storage error:", err)
		return task.ExitTaskFail
	}
	defer engine.Close()

	var lay *fixture.Layout
	if !d.resume {
		lay, err = fixture.Generate(fixture.Spec{
			Root: d.work, Seed: d.seed, Case: d.caseName,
			TargetBps: manifest.DefaultTargetBps,
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "fixture error:", err)
			return task.ExitTaskFail
		}
	} else {
		// Re-derive the deterministic layout paths without regenerating.
		lay = recoverLayout(d)
	}

	manifestPath := lay.ManifestHLS
	if d.format == "dash" {
		manifestPath = lay.ManifestDASH
	}
	cfg := task.PipelineConfig{
		WorkDir: d.work, ManifestPath: manifestPath, Kind: d.format,
		RTPCapture: lay.RTPCapturePath, Timescale: lay.Timescale,
		TargetBps: lay.TargetBps,
		Params: index.ParamSignature{
			"target_bps":   manifest.DefaultTargetBps,
			"format":       d.format,
			"fixture_seed": d.seed,
		},
		ExpectedSegmentCount: lay.Segments,
		InterruptAfter:       d.interruptAfter,
	}
	out, err := engine.Run(cfg, lay)
	if err != nil {
		return handleError(err, d)
	}
	printOutcome(out, d)
	return task.ExitOK
}

func recoverLayout(d demoFlags) *fixture.Layout {
	return &fixture.Layout{
		Root:           d.work,
		ManifestHLS:    filepath.Join(d.work, "master.m3u8"),
		ManifestDASH:   filepath.Join(d.work, "master.mpd"),
		RTPCapturePath: filepath.Join(d.work, "capture.rtp"),
		Timescale:      1000,
		TargetBps:      manifest.DefaultTargetBps,
	}
}

func handleError(err error, d demoFlags) int {
	se, ok := errorsx.AsError(err)
	if !ok {
		fmt.Fprintln(os.Stderr, "task error:", err)
		return task.ExitTaskFail
	}
	// Simulated interruption keeps the task resumable and uses code 4.
	if se.Category == errorsx.CatTask && strings.Contains(se.Detail, "simulated interruption") {
		fmt.Printf("interrupted=true category=%s stage=%s task=%s\n",
			se.Category, d.interruptAfter, se.Path)
		fmt.Println("state=checkpointed (re-run with --resume to continue)")
		return task.ExitInterrupted
	}
	// Structured input corruption: path, segment and category required.
	fmt.Fprintf(os.Stderr, "input error: category=%s path=%s segment=%d detail=%s\n",
		se.Category, se.Path, se.Segment, se.Detail)
	switch se.Category {
	case errorsx.CatStorage, errorsx.CatTask:
		return task.ExitTaskFail
	default:
		return task.ExitCorrupt
	}
}

func printOutcome(o *task.Outcome, d demoFlags) {
	lines := []struct{ k, v string }{
		{"target_bps", fmt.Sprint(o.TargetBps)},
		{"actual_bps", fmt.Sprint(o.ActualBps)},
		{"deviation_pct", fmt.Sprint(o.DeviationPct)},
		{"psnr_db", fmt.Sprint(o.PSNRdB)},
		{"alignment_ms", fmt.Sprint(o.AlignmentMs)},
		{"reused", fmt.Sprint(o.Reused)},
		{"recomputed", fmt.Sprint(o.Recomputed)},
		{"manifest_sha256", o.ManifestSHA},
	}
	for _, l := range lines {
		fmt.Printf("%s=%s\n", l.k, l.v)
	}
	// Machine-readable line for tests and audits.
	raw, _ := json.Marshal(o)
	fmt.Printf("json=%s\n", string(raw))
}
