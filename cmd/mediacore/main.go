// Command mediacore is the offline acceptance entry point for the local media
// processing kernel. It exposes two subcommands:
//
//	mediacore fixture --dir DIR --case all|NAME   generate deterministic fixtures
//	mediacore run --input FILE --output DIR [flags] run the full pipeline
//
// Exit codes: 0 pass, 2 corrupt media or unmet threshold, 3 internal/IO error.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mediacore/internal/ebml"
	"mediacore/internal/fixture"
	"mediacore/internal/pipeline"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(pipeline.ExitInternal)
	}
	switch os.Args[1] {
	case "fixture":
		os.Exit(runFixture(os.Args[2:]))
	case "run":
		os.Exit(runPipeline(os.Args[2:]))
	case "-h", "--help", "help":
		usage()
		os.Exit(pipeline.ExitOK)
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", os.Args[1])
		usage()
		os.Exit(pipeline.ExitInternal)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `mediacore - local media processing kernel

Usage:
  mediacore fixture --dir DIR --case all|<case>
  mediacore run --input FILE --output DIR [--rate 48000] [--layout stereo]
                [--lufs -18] [--resume] [--report]

Cases:
  `+strings.Join(fixture.AllCases, ", ")+`
`)
}

func runFixture(args []string) int {
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	dir := fs.String("dir", "", "output directory for generated fixtures")
	caseName := fs.String("case", "all", "fixture case name or 'all'")
	if err := fs.Parse(args); err != nil {
		return pipeline.ExitInternal
	}
	if *dir == "" {
		fmt.Fprintln(os.Stderr, "fixture: --dir is required")
		return pipeline.ExitInternal
	}
	if err := os.MkdirAll(*dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "fixture: mkdir: %v\n", err)
		return pipeline.ExitInternal
	}
	names := fixture.AllCases
	if *caseName != "all" {
		if !knownCase(*caseName) {
			fmt.Fprintf(os.Stderr, "fixture: unknown case %q\n", *caseName)
			return pipeline.ExitInternal
		}
		names = []string{*caseName}
	}
	for _, name := range names {
		data := fixture.Generate(name)
		path := filepath.Join(*dir, name+".webm")
		if err := writeAtomicCLI(path, data); err != nil {
			fmt.Fprintf(os.Stderr, "fixture: write %s: %v\n", name, err)
			return pipeline.ExitInternal
		}
		fmt.Printf("generated %s (%d bytes)\n", path, len(data))
	}
	return pipeline.ExitOK
}

func runPipeline(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	input := fs.String("input", "", "input WebM/EBML file")
	output := fs.String("output", "", "output directory")
	rate := fs.Int("rate", 48000, "target sample rate")
	layout := fs.String("layout", "stereo", "target channel layout")
	lufs := fs.Float64("lufs", -18, "target integrated loudness (LUFS)")
	resume := fs.Bool("resume", false, "resume using persisted index/cache state")
	report := fs.Bool("report", false, "emit the full structured report")
	if err := fs.Parse(args); err != nil {
		return pipeline.ExitInternal
	}
	if *input == "" || *output == "" {
		fmt.Fprintln(os.Stderr, "run: --input and --output are required")
		return pipeline.ExitInternal
	}
	statePath := filepath.Join(*output, ".mediacore-state.json")
	opts := pipeline.Options{
		InputPath: *input, OutputDir: *output, TargetRate: *rate,
		Layout: *layout, TargetLUFS: *lufs, Report: *report,
		Resume: *resume, StatePath: statePath,
	}
	rep, err := pipeline.Run(opts)
	if rep != nil {
		printHuman(rep, *report)
		if *report {
			writeJSONReport(*output, rep)
		}
	}
	if err != nil {
		if me, ok := ebml.AsMediaError(err); ok {
			fmt.Fprintf(os.Stderr, "error: code=%s stage=%s offset=%d path=%s: %s\n",
				me.Code, me.Stage, me.Offset, me.Path.String(), me.Detail)
			if me.Recoverable {
				fmt.Fprintln(os.Stderr, "disposition: block isolated, processing continued")
			} else if rep != nil && rep.ExitCode == pipeline.ExitCorrupt {
				fmt.Fprintln(os.Stderr, "disposition: stopped at indeterminate boundary; no bytes skipped")
			}
		} else {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
		}
		if rep != nil {
			return rep.ExitCode
		}
		return pipeline.ExitInternal
	}
	return rep.ExitCode
}

func printHuman(r *pipeline.Report, full bool) {
	fmt.Println("=== mediacore report ===")
	fmt.Printf("input:            %s\n", r.InputPath)
	fmt.Printf("exit code:        %d\n", r.ExitCode)
	fmt.Printf("tracks:           %d\n", r.TrackCount)
	fmt.Printf("parsed blocks:    %d\n", r.ParsedBlocks)
	fmt.Printf("input frames:     %d\n", r.InputFrames)
	fmt.Printf("output frames:    %d\n", r.OutputFrames)
	fmt.Printf("sample rate:      %d Hz\n", r.SampleRate)
	fmt.Printf("channels:         %d\n", r.Channels)
	fmt.Printf("integrated LUFS:  %.2f\n", r.LUFS)
	fmt.Printf("true peak:        %.2f dBTP\n", r.TruePeakDBTP)
	fmt.Printf("loudness error:   %.2f LU\n", r.LoudnessError)
	fmt.Printf("peak ok:          %t\n", r.PeakOK)
	fmt.Printf("verdict pass:     %t\n", r.VerdictPass)
	fmt.Printf("RTP packets:      %d (seq %d..%d, ts %d..%d, payload %d B)\n",
		r.RTP.PacketCount, r.RTP.FirstSequence, r.RTP.LastSequence,
		r.RTP.FirstTS, r.RTP.LastTS, r.RTP.PayloadBytes)
	fmt.Printf("MP4 cross-check:  ok=%t boxes=%d mdat=%d B\n",
		r.MP4.OK, r.MP4.BoxCount, r.MP4.MDatBytes)
	printCache(r)
	printBudgets(r)
	printIntervals(r)
	printStages(r)
	fmt.Printf("summary:          %s\n", r.Summary)
	if full {
		fmt.Println("(full JSON report written to report.json in the output directory)")
	}
}

func printCache(r *pipeline.Report) {
	fmt.Println("--- cache / index ---")
	ir := r.Cache.IndexReason
	if ir == "" {
		ir = "reusable"
	}
	cr := r.Cache.CacheReason
	if cr == "" {
		cr = "reusable"
	}
	fmt.Printf("index:            %s\n", ir)
	fmt.Printf("cache:            %s (reused=%t)\n", cr, r.Cache.ReusedCache)
	if r.Cache.Previous != nil {
		fmt.Printf("previous file fp: %.12s...\n", r.Cache.Previous.File)
		fmt.Printf("current  file fp: %.12s...\n", r.Cache.Fingerprint.File)
	}
}

func printBudgets(r *pipeline.Report) {
	fmt.Println("--- budgets ---")
	for _, b := range r.Budgets {
		status := "within"
		if b.Exceeded {
			status = "EXCEEDED"
		}
		fmt.Printf("%-8s limit=%d used=%d (%s)\n", b.Name, b.Limit, b.Used, status)
	}
}

func printIntervals(r *pipeline.Report) {
	fmt.Println("--- anomaly intervals ---")
	if len(r.Intervals) == 0 {
		fmt.Println("none")
		return
	}
	for _, iv := range r.Intervals {
		fmt.Printf("%-9s %12d ns .. %12d ns  %s\n",
			iv.Kind, iv.StartNanos, iv.EndNanos, iv.Conclusion)
	}
}

func printStages(r *pipeline.Report) {
	fmt.Println("--- stages ---")
	for _, st := range r.Stages {
		fmt.Printf("%-10s %s\n", st.Name, st.Status)
		for _, e := range st.Errors {
			disp := "fatal"
			if e.Recoverable {
				disp = "isolated"
			}
			fmt.Printf("           [%s] %s off=%d path=%s: %s\n",
				disp, e.Code, e.Offset, e.Path.String(), e.Detail)
		}
	}
}

func writeJSONReport(dir string, r *pipeline.Report) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "report json: %v\n", err)
		return
	}
	if err := writeAtomicCLI(filepath.Join(dir, "report.json"), b); err != nil {
		fmt.Fprintf(os.Stderr, "write report: %v\n", err)
	}
}

func writeAtomicCLI(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".mc-cli-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}

func knownCase(name string) bool {
	for _, c := range fixture.AllCases {
		if c == name {
			return true
		}
	}
	return false
}
