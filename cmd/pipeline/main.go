// Command pipeline runs the broadcast remuxing pipeline against synthesized
// fixtures and prints the acceptance metrics to the terminal.
//
// Usage:
//
//	go run ./cmd/pipeline demo --seed 7 --cases normal,damaged,recovery --out /tmp/media-demo
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mediapipeline/internal/fixture"
	"mediapipeline/internal/pipeline"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "pipeline: %v\n", err)
		os.Exit(2)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		usage()
		return fmt.Errorf("missing subcommand")
	}
	switch args[0] {
	case "demo":
		return demo(args[1:])
	case "-h", "--help", "help":
		usage()
		return nil
	default:
		usage()
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: pipeline demo --seed <int> --cases <a,b,c> --out <dir>")
}

func demo(args []string) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	seed := fs.Int64("seed", 1, "deterministic fixture seed")
	casesFlag := fs.String("cases", "normal,damaged,recovery", "comma-separated scenarios")
	outDir := fs.String("out", "/tmp/media-demo", "output directory for reports and fixtures")
	if err := fs.Parse(args); err != nil {
		return err
	}

	scenarios, err := parseCases(*casesFlag)
	if err != nil {
		return err
	}

	res, err := pipeline.Run(pipeline.Config{
		Seed:      *seed,
		Scenarios: scenarios,
		Gate:      pipeline.DefaultGate(),
		Budget:    pipeline.DefaultBudget(),
	})
	if err != nil {
		return err
	}

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		return fmt.Errorf("create out dir: %w", err)
	}

	printSummary(res)
	if err := writeArtifacts(*outDir, *seed, scenarios, res); err != nil {
		return err
	}

	if !res.AllOK {
		// Non-zero exit signals at least one failed scenario, per contract.
		os.Exit(1)
	}
	return nil
}

func parseCases(s string) ([]fixture.Scenario, error) {
	valid := map[fixture.Scenario]bool{
		fixture.Normal: true, fixture.Damaged: true, fixture.Recovery: true,
	}
	var out []fixture.Scenario
	for _, name := range strings.Split(s, ",") {
		name = strings.TrimSpace(name)
		sc := fixture.Scenario(name)
		if !valid[sc] {
			return nil, fmt.Errorf("unknown case %q (want normal|damaged|recovery)", name)
		}
		out = append(out, sc)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no cases selected")
	}
	return out, nil
}

// printSummary emits every contract field in a stable, greppable shape.
func printSummary(res *pipeline.RunResult) {
	fmt.Printf("seed=%d all_ok=%t run_digest=%s\n", res.Seed, res.AllOK, res.Digest)
	for _, sr := range res.Results {
		r := sr.Report
		fmt.Printf("\n[scenario=%s ok=%t]\n", sr.Scenario, sr.OK)
		fmt.Printf("  av_sync_ms=%g\n", r.AVSyncMS)
		fmt.Printf("  loss_recovery_rate=%g\n", r.LossRecovery)
		fmt.Printf("  p95_latency_ms=%g\n", r.P95LatencyMS)
		fmt.Printf("  rendition_boundary_ms=%g\n", r.BoundaryMS)
		fmt.Printf("  config_reason=%s\n", r.ConfigReason)
		fmt.Printf("  error_code=%s\n", r.ErrorCode)
		fmt.Printf("  digest=%s\n", r.Digest)
		if len(sr.FailedLayers) > 0 {
			fmt.Printf("  failed_layers=%s\n", strings.Join(sr.FailedLayers, ","))
		}
		for _, e := range r.TrackErrors {
			fmt.Printf("  - error_code=%s track=%q offset=%d :: %s\n",
				e.Code, e.Track, e.Offset, e.Message)
		}
	}
}

// writeArtifacts persists the JSON report and the generated fixture bytes so
// a failed layer can be re-inspected offline.
func writeArtifacts(dir string, seed int64, scenarios []fixture.Scenario, res *pipeline.RunResult) error {
	reportPath := filepath.Join(dir, "report.json")
	b, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(reportPath, b, 0o644); err != nil {
		return err
	}
	// Persist one fixture bundle per scenario for offline inspection. Each
	// gets a freshly seeded generator so the bytes match a standalone run.
	for _, sc := range scenarios {
		spec := fixture.NewGenerator(seed).Build(seed, sc)
		sd := filepath.Join(dir, string(sc))
		if err := os.MkdirAll(sd, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(sd, "sample.mp4"), spec.MP4, 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(sd, "sample.mxf"), spec.MXF, 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("\nartifacts written to %s\n", dir)
	return nil
}
