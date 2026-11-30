// Command streamcheck is the terminal acceptance adapter. It only drives the
// reusable pipeline library: it never implements parsing or media logic.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"streamcheck/fixture"
	"streamcheck/manifest"
	"streamcheck/pipeline"
	"streamcheck/timeline"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}
	var err error
	switch os.Args[1] {
	case "demo":
		err = runDemo(os.Args[2:])
	case "verify":
		err = runVerify(os.Args[2:])
	case "-h", "--help", "help":
		usage()
		os.Exit(1)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage()
		os.Exit(1)
	}
	if err != nil {
		if pe, ok := err.(*exitError); ok {
			fmt.Fprintln(os.Stderr, pe.Error())
			os.Exit(pe.code)
		}
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
}

type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

func failInput(format string, args ...any) error {
	return &exitError{code: 2, msg: fmt.Sprintf(format, args...)}
}
func failArgs(format string, args ...any) error {
	return &exitError{code: 1, msg: fmt.Sprintf(format, args...)}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: streamcheck demo --case normal|damaged|fatal-drift --out DIR")
	fmt.Fprintln(os.Stderr, "       streamcheck verify --dir DIR")
}

// runConfig is persisted so verify can reproduce the exact pipeline run.
type runConfig struct {
	Case       string
	Renditions []pipeline.RenditionInput
	Stats      timeline.Stats
}

func runDemo(args []string) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	demoCase := fs.String("case", "", "demo case: normal, damaged, fatal-drift")
	out := fs.String("out", "", "output directory")
	if err := fs.Parse(args); err != nil {
		return failArgs("argument error: %v", err)
	}
	switch *demoCase {
	case fixture.CaseNormal, fixture.CaseDamaged, fixture.CaseFatal:
	default:
		return failArgs("unknown --case %q", *demoCase)
	}
	if *out == "" {
		return failArgs("--out is required")
	}

	layout, err := fixture.Generate(*out, *demoCase)
	if err != nil {
		return failInput("fixture generation failed: %v", err)
	}
	cfg := runConfig{Case: *demoCase, Stats: layout.Stats()}
	for _, s := range layout.Renditions {
		cfg.Renditions = append(cfg.Renditions, pipeline.RenditionInput{
			ID: s.ID, Width: s.Width, Height: s.Height,
			VideoStartSeq: fixture.VideoStartSeq,
			AudioStartSeq: fixture.AudioStartSeq,
			VideoSSRC:     s.SSRC,
		})
	}
	res, err := pipeline.Run(pipeline.Config{
		InputDir: *out, Renditions: cfg.Renditions,
		Window: fixture.ReorderWindow, Stats: cfg.Stats,
	})
	if err != nil {
		return failInput("pipeline failed: %v", err)
	}
	if err := writeJSON(filepath.Join(*out, "run.json"), cfg); err != nil {
		return failArgs("write run.json: %v", err)
	}
	if res.Manifest != nil {
		if _, err := manifest.Write(*out, res.Manifest); err != nil {
			return failInput("write manifest: %v", err)
		}
		fmt.Print(manifest.Summary(res.Manifest))
	}
	if err := os.WriteFile(filepath.Join(*out, "report.txt"), []byte(res.Report.Text()), 0o644); err != nil {
		return failArgs("write report: %v", err)
	}
	fmt.Print(res.Report.Text())
	if res.Report.FatalErrors > 0 {
		return failInput("unrecoverable input errors: %d", res.Report.FatalErrors)
	}
	return nil
}

func runVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	dir := fs.String("dir", "", "demo output directory")
	if err := fs.Parse(args); err != nil {
		return failArgs("argument error: %v", err)
	}
	if *dir == "" {
		return failArgs("--dir is required")
	}
	stored, err := os.ReadFile(filepath.Join(*dir, "run.json"))
	if err != nil {
		return failArgs("missing run.json in %s: %v", *dir, err)
	}
	var cfg runConfig
	if err := json.Unmarshal(stored, &cfg); err != nil {
		return failArgs("invalid run.json: %v", err)
	}
	res, err := pipeline.Run(pipeline.Config{
		InputDir: *dir, Renditions: cfg.Renditions,
		Window: fixture.ReorderWindow, Stats: cfg.Stats,
	})
	if err != nil {
		return failInput("pipeline failed: %v", err)
	}
	if res.Manifest == nil {
		return failInput("manifest could not be rebuilt: %s", res.Align.RejectReason)
	}
	fresh, err := json.MarshalIndent(res.Manifest, "", "  ")
	if err != nil {
		return failArgs("re-marshal manifest: %v", err)
	}
	storedManifest, err := os.ReadFile(filepath.Join(*dir, "manifest.json"))
	if err != nil {
		return failArgs("missing manifest.json: %v", err)
	}
	if string(fresh)+"\n" != string(storedManifest) {
		return failInput("manifest mismatch: re-run is not deterministic")
	}
	if res.Report.MaxAlignmentTicks > 1 {
		return failInput("alignment error %d ticks exceeds 1", res.Report.MaxAlignmentTicks)
	}
	if res.Report.FatalErrors > 0 {
		return failInput("unrecoverable input errors: %d", res.Report.FatalErrors)
	}
	fmt.Printf("verify=pass dir=%s segments=%d max_alignment_error_ticks=%d\n",
		*dir, res.Manifest.SegmentCount, res.Report.MaxAlignmentTicks)
	return nil
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}
