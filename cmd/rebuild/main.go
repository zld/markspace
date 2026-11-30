// Command rebuild is the offline acceptance adapter. It generates fixtures,
// rebuilds a monotonic timeline from an event log and an MP4 media trace,
// writes a chunked randomly accessible index, and prints verification values.
// Exit codes: 0 done, 2 corrupt input, 3 local IO/checksum failure,
// 4 interrupted with a checkpoint saved.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"rtrepair/internal/batch"
	merrors "rtrepair/internal/errors"
	"rtrepair/internal/fixture"
	"rtrepair/internal/mp4"
	"rtrepair/internal/report"
)

func main() {
	code := run(os.Args[1:])
	os.Exit(int(code))
}

func run(args []string) merrors.ExitCode {
	if len(args) == 0 {
		usage()
		return merrors.ExitCorruptInput
	}
	switch args[0] {
	case "fixture":
		return runFixture(args[1:])
	case "run":
		return runRebuild(args[1:])
	case "-h", "--help", "help":
		usage()
		return merrors.ExitOK
	default:
		fmt.Fprintf(os.Stderr, "unknown subcommand %q\n", args[0])
		usage()
		return merrors.ExitCorruptInput
	}
}

func usage() {
	fmt.Fprintln(os.Stderr,
		"usage:\n"+
			"  rebuild fixture [--case normal|boundary] --dir DIR\n"+
			"  rebuild run --events F --trace F --index F --chunk N\n"+
			"             [--resume] [--stop-after-checkpoint N] [--window N]")
}

func runFixture(args []string) merrors.ExitCode {
	fs := newFlags(args)
	dir, ok := fs.stringValue("--dir")
	if !ok {
		fmt.Fprintln(os.Stderr, "fixture requires --dir")
		return merrors.ExitCorruptInput
	}
	which, _ := fs.stringValue("--case")
	if which == "" {
		which = fixture.CaseNormal
	}
	res, err := fixture.Generate(dir, which)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fixture failed: %v\n", err)
		return merrors.CodeOf(err)
	}
	fmt.Printf("fixture=%s\n", which)
	fmt.Printf("events=%s\n", res.EventsPath)
	fmt.Printf("trace=%s\n", res.TracePath)
	fmt.Printf("packets=%d trace_samples=%d\n", res.Packets, res.TraceSamples)
	return merrors.ExitOK
}

func runRebuild(args []string) merrors.ExitCode {
	fs := newFlags(args)
	events, ok1 := fs.stringValue("--events")
	trace, ok2 := fs.stringValue("--trace")
	indexPath, ok3 := fs.stringValue("--index")
	if !ok1 || !ok2 || !ok3 {
		fmt.Fprintln(os.Stderr, "run requires --events, --trace and --index")
		return merrors.ExitCorruptInput
	}
	chunk := fs.intValue("--chunk", 16)
	window := fs.intValue("--window", 16)
	stopAfter := fs.intValue("--stop-after-checkpoint", 0)
	resume := fs.boolValue("--resume")

	// Ensure the index's parent directory exists for first-run/interrupt
	// workflows that point into a fresh output directory.
	if dir := filepath.Dir(indexPath); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "create index dir: %v\n", err)
			return merrors.ExitLocalFailure
		}
	}

	// Media trace is scanned first; corrupt fragments are retained as problems
	// rather than aborting the whole run.
	tf, err := os.Open(trace)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open trace: %v\n", err)
		return merrors.ExitLocalFailure
	}
	scan, scanErr := mp4.ScanTrace(tf, trace)
	tf.Close()
	if scanErr != nil {
		fmt.Fprintf(os.Stderr, "trace parse: %v\n", scanErr)
		return merrors.CodeOf(scanErr)
	}

	ef, err := os.Open(events)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open events: %v\n", err)
		return merrors.ExitLocalFailure
	}
	defer ef.Close()

	runner := batch.NewRunner(batch.RunOptions{
		IndexPath:        indexPath,
		ChunkSize:        chunk,
		ReorderWindow:    window,
		AACSamples:       1024,
		Resume:           resume,
		StopAfterCheckpt: stopAfter,
	})
	result, runErr := runner.Execute(ef, events, scan)
	if result == nil {
		fmt.Fprintf(os.Stderr, "run failed: %v\n", runErr)
		return merrors.CodeOf(runErr)
	}
	defer result.Store.Close()

	metrics, mErr := report.FromBuildAndStore(result.Build, result.Store, result.ResumedChunks)
	if mErr != nil {
		fmt.Fprintf(os.Stderr, "metrics failed: %v\n", mErr)
		return merrors.ExitLocalFailure
	}
	printMetrics(metrics, scan, result, runErr)
	if runErr != nil {
		return merrors.CodeOf(runErr)
	}
	return merrors.ExitOK
}

func printMetrics(m *report.Metrics, scan *mp4.Scan, r *batch.RunResult, runErr error) {
	fmt.Printf("roundtrip=%.3f\n", m.RoundTrip)
	fmt.Printf("keyframe_hit=%.3f\n", m.KeyframeHit)
	fmt.Printf("entries=%d\n", m.TotalEntries)
	fmt.Printf("gaps=%d duplicates=%d late=%d wraps=%d\n", m.Gaps, m.Duplicates, m.Late, m.Wraps)
	fmt.Printf("source_switch=%d clock_rewind=%d\n", m.SourceSwitches, m.ClockRewinds)
	fmt.Printf("ingest_errors=%d mp4_problems=%d\n", m.IngestErrors, m.MP4Problems)
	fmt.Printf("chunks=%d resumed_chunks=%d\n", m.Chunks, m.ResumedChunks)
	fmt.Printf("timeline_seconds=%.3f\n", m.TimelineSeconds)
	fmt.Printf("content_hash=%s\n", m.ContentHash)
	printDetails(r)
	for i, h := range report.FragmentHashes(scan) {
		fmt.Printf("fragment_hash[%d]=%s\n", i, h)
	}
	if runErr != nil {
		fmt.Printf("status=%s\n", reasonOf(runErr))
	} else {
		fmt.Println("status=ok")
	}
}

// printDetails emits original offsets for wraps, gaps and duplicates so the
// boundary sample demonstrates traceability back to raw records.
func printDetails(r *batch.RunResult) {
	st := r.Build.Stats
	for _, d := range st.WrapDetails {
		fmt.Printf("wrap@offset=%d extseq=%d\n", d.Offset, d.ExtendedSeq)
	}
	for _, d := range st.GapDetails {
		fmt.Printf("gap@offset=%d extseq=%d\n", d.Offset, d.ExtendedSeq)
	}
	for _, d := range st.DupDetails {
		fmt.Printf("duplicate@offset=%d extseq=%d\n", d.Offset, d.ExtendedSeq)
	}
	for _, b := range st.Boundaries {
		fmt.Printf("boundary@offset=%d reason=%s source=%s\n", b.Offset, b.Kind, b.Source)
	}
}

func reasonOf(err error) string {
	if me, ok := err.(*merrors.Error); ok {
		return string(me.Reason)
	}
	return strings.TrimSpace(err.Error())
}
