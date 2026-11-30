// Command rtx is the terminal entrypoint for the local RTP regression
// pipeline: it materializes fixtures, plans and produces traces, and verifies
// them independently.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/zld/rtx/internal/clock"
	"github.com/zld/rtx/internal/container"
	"github.com/zld/rtx/internal/fixture"
	"github.com/zld/rtx/internal/index"
	"github.com/zld/rtx/internal/manifest"
	"github.com/zld/rtx/internal/planner"
	"github.com/zld/rtx/internal/verify"
	"github.com/zld/rtx/internal/worker"
)

// Exit codes are part of the CLI contract.
const (
	ExitOK          = 0
	ExitInputFailed = 1
	ExitBudget      = 2
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return ExitBudget
	}
	switch args[0] {
	case "fixture":
		return cmdFixture(args[1:])
	case "run":
		return cmdRun(args[1:])
	case "verify":
		return cmdVerify(args[1:])
	case "-h", "--help", "help":
		usage()
		return ExitOK
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", args[0])
		usage()
		return ExitBudget
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage: rtx <command> [flags]

  fixture --out DIR
      Write the deterministic MP4/MOV fixture set to DIR.

  run --input FILE --target-bps N --budget-ms N --out DIR [--concurrency N]
      Plan, produce and index RTP traces for FILE. Reuses verified results
      when content and parameters are unchanged.

  verify --input FILE --out DIR [--target-bps N]
      Independently re-check the traces in DIR against FILE.
`)
}

// fail prints a structured or plain error and returns the exit code for its
// class. Input and verification failures map to 1; parameter and budget
// refusals map to 2.
func fail(err error) int {
	fmt.Fprintf(os.Stderr, "rtx: %v\n", err)
	return classifyExit(err)
}

func classifyExit(err error) int {
	var ce *clock.Error
	if errors.As(err, &ce) {
		switch ce.Kind {
		case clock.ErrLimit:
			return ExitBudget
		case clock.ErrVerify, clock.ErrTruncated, clock.ErrBackward, clock.ErrDiscontinuity,
			clock.ErrOverflow, clock.ErrTrack, clock.ErrEmpty:
			return ExitInputFailed
		}
	}
	return ExitInputFailed
}

func cmdFixture(args []string) int {
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	out := fs.String("out", "", "output directory")
	if err := fs.Parse(args); err != nil {
		return ExitBudget
	}
	if *out == "" {
		fmt.Fprintln(os.Stderr, "rtx fixture: --out is required")
		return ExitBudget
	}
	files, err := fixture.WriteSet(*out)
	if err != nil {
		return fail(err)
	}
	for _, f := range files {
		fmt.Printf("wrote %s\n", f)
	}
	return ExitOK
}

type runSummary struct {
	Input          string           `json:"input"`
	OutputDir      string           `json:"out"`
	TargetBPS      int64            `json:"target_bps"`
	ActualBPS      int64            `json:"actual_bps"`
	Action         string           `json:"action"`
	Reason         string           `json:"reason"`
	Content        string           `json:"content_digest"`
	Container      string           `json:"container_digest"`
	ReusedAssets   int              `json:"reused_assets"`
	Packets        int              `json:"packets"`
	PayloadBytes   int64            `json:"payload_bytes"`
	WireBytes      int64            `json:"wire_bytes"`
	ManifestDigest string           `json:"manifest_digest"`
	Artifacts      []index.Artifact `json:"artifacts"`
	ElapsedMS      int64            `json:"elapsed_ms"`
}

func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	input := fs.String("input", "", "input MP4/MOV file")
	target := fs.Int64("target-bps", 0, "target bitrate in bits per second")
	budget := fs.Int64("budget-ms", 0, "processing budget in milliseconds")
	out := fs.String("out", "", "output directory")
	concurrency := fs.Int("concurrency", 2, "worker concurrency")
	indexDir := fs.String("index", "", "index directory (defaults to OUT/.index)")
	if err := fs.Parse(args); err != nil {
		return ExitBudget
	}
	if *input == "" || *out == "" || *target == 0 || *budget == 0 {
		fmt.Fprintln(os.Stderr, "rtx run: --input, --target-bps, --budget-ms and --out are required")
		return ExitBudget
	}
	if *indexDir == "" {
		*indexDir = filepath.Join(*out, ".index")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *concurrency < 0 || *concurrency > planner.DefaultLimits().MaxConcurrency {
		fmt.Fprintf(os.Stderr, "rtx run: concurrency %d outside [0,%d]\n", *concurrency, planner.DefaultLimits().MaxConcurrency)
		return ExitBudget
	}
	asset, err := container.ReadFile(*input, container.DefaultLimits())
	if err != nil {
		return fail(err)
	}
	raw, err := os.ReadFile(*input)
	if err != nil {
		return fail(err)
	}
	dg, err := container.Compute(asset, raw)
	if err != nil {
		return fail(err)
	}

	in := planner.Input{PayloadBytes: dg.Bytes, DurationNS: 0, Samples: 0}
	var payload int64
	for _, tr := range asset.Tracks {
		for _, s := range tr.Samples {
			payload += int64(len(s.Data))
		}
		if d := trackDurationNS(tr); d > in.DurationNS {
			in.DurationNS = d
		}
		in.Samples += len(tr.Samples)
	}
	in.PayloadBytes = payload

	plan, err := planner.Evaluate(planner.Request{TargetBPS: *target, BudgetMS: *budget, Concurrency: *concurrency},
		in, planner.DefaultLimits())
	if err != nil {
		return fail(err)
	}
	params := plan.Params
	paramsKey := params.ParamsKey()

	store, err := index.Open(*indexDir)
	if err != nil {
		return fail(err)
	}
	assetDir := filepath.Join(*out, dg.Content[:16])
	dec := index.Decide(store, dg, paramsKey, asset)
	summary := runSummary{Input: *input, OutputDir: *out, TargetBPS: *target,
		ActualBPS: plan.EffectiveBPS, Action: dec.Action, Reason: dec.Reason,
		Content: dg.Content, Container: dg.Container}

	if dec.Action == index.ActionReuse {
		summary.ReusedAssets = 1
		summary.ManifestDigest = dec.Reuse.ManifestDigest
		summary.Artifacts = dec.Reuse.Artifacts
		printJSON(summary)
		return ExitOK
	}

	// An existing verified directory for a different parameter set stays put:
	// artifacts are namespaced by content and the index is keyed by params.
	start := time.Now()
	res, err := worker.Run(ctx, assetDir, asset, params)
	if err != nil {
		return fail(err)
	}
	m := manifest.Build(*input, int64(len(raw)), dg.Content, dg.Container, paramsKey, *target, res)
	mdig, err := manifest.Write(assetDir, m)
	if err != nil {
		return fail(err)
	}
	summary.Packets = res.Packets
	summary.PayloadBytes = res.PayloadBytes
	summary.WireBytes = res.TotalBytes
	summary.ManifestDigest = mdig.SHA256
	for _, d := range res.Digests {
		summary.Artifacts = append(summary.Artifacts, index.Artifact{Name: d.Name, Bytes: d.Bytes, SHA256: d.SHA256})
	}

	// Verify before indexing: a failed product must never enter the index.
	rep, err := verify.Check(*input, assetDir, *target, 0, verify.DefaultTolerances())
	if err != nil {
		return fail(err)
	}
	if !rep.Pass {
		for _, f := range rep.Failures {
			fmt.Fprintf(os.Stderr, "verification: %s\n", f)
		}
		return fail(&clock.Error{Kind: clock.ErrVerify, Sample: -1, Offset: 0,
			Detail: "produced artifacts failed verification"})
	}

	entry := index.Entry{
		Content: dg.Content, Container: dg.Container, ParamsKey: paramsKey,
		TrackTiming: dg.TrackTiming, TrackLayout: dg.TrackLayout,
		Dir:            relDir(assetDir, *indexDir),
		ManifestDigest: mdig.SHA256,
		Artifacts:      summary.Artifacts,
		InputPath:      *input,
		Status:         index.StatusVerified,
	}
	if err := store.Upsert(entry); err != nil {
		return fail(err)
	}
	summary.ElapsedMS = time.Since(start).Milliseconds()
	printJSON(summary)
	return ExitOK
}

func cmdVerify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	input := fs.String("input", "", "source MP4/MOV file")
	out := fs.String("out", "", "run output directory")
	target := fs.Int64("target-bps", 0, "target bitrate; defaults to the manifest's")
	indexDir := fs.String("index", "", "index directory (defaults to OUT/.index)")
	if err := fs.Parse(args); err != nil {
		return ExitBudget
	}
	if *input == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "rtx verify: --input and --out are required")
		return ExitBudget
	}
	if *indexDir == "" {
		*indexDir = filepath.Join(*out, ".index")
	}
	asset, err := container.ReadFile(*input, container.DefaultLimits())
	if err != nil {
		return fail(err)
	}
	raw, err := os.ReadFile(*input)
	if err != nil {
		return fail(err)
	}
	dg, err := container.Compute(asset, raw)
	if err != nil {
		return fail(err)
	}
	assetDir := filepath.Join(*out, dg.Content[:16])
	t := *target
	if t == 0 {
		if m, err := manifest.Read(assetDir); err == nil {
			t = m.TargetBPS
		}
	}
	// Reused count reflects whether this output dir was served from the index
	// for the current content and parameters.
	reused := 0
	if store, err := index.Open(*indexDir); err == nil {
		dirRel := relDir(assetDir, *indexDir)
		for _, e := range store.FindByContent(dg.Content) {
			if e.Dir == dirRel {
				reused = 1
			}
		}
	}
	rep, err := verify.Check(*input, assetDir, t, reused, verify.DefaultTolerances())
	if err != nil {
		return fail(err)
	}
	b, _ := rep.JSON()
	os.Stdout.Write(b)
	if !rep.Pass {
		return ExitInputFailed
	}
	return ExitOK
}

func printJSON(v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "rtx: %v\n", err)
		return
	}
	fmt.Printf("%s\n", b)
}

func trackDurationNS(tr container.Track) int64 {
	var total int64
	for _, s := range tr.Samples {
		if tr.Timescale == 0 {
			return 0
		}
		total += s.DurationTicks * int64(clock.NanosPerSecond) / int64(tr.Timescale)
	}
	return total
}

func relDir(out, indexDir string) string {
	absOut, err1 := filepath.Abs(out)
	absIdx, err2 := filepath.Abs(indexDir)
	if err1 != nil || err2 != nil {
		return out
	}
	rel, err := filepath.Rel(absIdx, absOut)
	if err != nil {
		return out
	}
	return rel
}
