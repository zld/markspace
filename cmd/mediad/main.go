// Command mediad is the terminal entry point for the offline media batch
// pipeline. It only drives the reusable libraries in this module.
//
// Exit codes: 0 success, 1 input or processing failure, 2 bad arguments.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"mediad/demo"
	"mediad/index"
	"mediad/media"
	"mediad/pipeline"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: mediad <demo|check|version> [flags]")
		return 2
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, "mediad manifest schema", pipeline.ManifestVersion)
		return 0
	case "check":
		return runCheck(args[1:], stdout, stderr)
	case "demo":
		return runDemo(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "mediad: unknown command %q\n", args[0])
		return 2
	}
}

func runDemo(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	fs.SetOutput(stderr)
	seed := fs.Int64("seed", 7, "deterministic corpus seed")
	loss := fs.Float64("loss", 0.04, "fraction of RTP packets to drop (0..1)")
	chunk := fs.Int("chunk-size", 64, "manifest rows committed per checkpoint chunk")
	stopAfter := fs.Int("stop-after-chunks", 0, "stop after N committed chunks to simulate an interruption")
	report := fs.String("report", "stdout", "report destination: stdout, stderr, or a file path")
	workDir := fs.String("work", "", "work directory (default: <tmp>/mediad-demo)")
	replace := fs.Bool("replace-input", false, "rewrite an input in place before running, to test index invalidation")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "mediad demo: unexpected arguments %v\n", fs.Args())
		return 2
	}
	if *loss < 0 || *loss > 1 {
		fmt.Fprintln(stderr, "mediad demo: --loss must be within [0,1]")
		return 2
	}
	if *chunk <= 0 {
		fmt.Fprintln(stderr, "mediad demo: --chunk-size must be positive")
		return 2
	}
	if *stopAfter < 0 {
		fmt.Fprintln(stderr, "mediad demo: --stop-after-chunks must not be negative")
		return 2
	}

	dir, cleanup, err := workdir(*workDir)
	if err != nil {
		fmt.Fprintf(stderr, "mediad demo: %v\n", err)
		return 1
	}
	defer cleanup()

	corpus, err := demo.Generate(dir, *seed, *loss, demo.DefaultSpecs())
	if err != nil {
		fmt.Fprintf(stderr, "mediad demo: %v\n", err)
		return 1
	}
	if *replace {
		if err := demo.Replacement(corpus.Replaced); err != nil {
			fmt.Fprintf(stderr, "mediad demo: %v\n", err)
			return 1
		}
	}

	store, err := index.OpenStore(filepath.Join(dir, "index"))
	if err != nil {
		fmt.Fprintf(stderr, "mediad demo: %v\n", err)
		return 1
	}
	cp, err := index.OpenCheckpoint(filepath.Join(dir, "checkpoint"))
	if err != nil {
		fmt.Fprintf(stderr, "mediad demo: %v\n", err)
		return 1
	}
	cache := index.NewCache(4 << 20)

	cfg := pipeline.JobConfig{
		JobKey:          fmt.Sprintf("demo-seed-%d", *seed),
		Inputs:          corpus.Inputs,
		ChunkSize:       *chunk,
		StopAfterChunks: *stopAfter,
		MaxFrameSlack:   1,
		GapWindow:       64,
		RTPCaptures:     map[string]string{corpus.Capture: "audio"},
	}
	res, err := pipeline.Run(cfg, store, cp, cache)
	stopped := pipeline.ErrStopped{}
	isStop := errors.As(err, &stopped)
	if err != nil && !isStop {
		fmt.Fprintf(stderr, "mediad demo: job failed: %v\n", err)
		return 1
	}

	// The corrupt samples must be rejected; a clean parse here is a failure
	// of the acceptance criteria, not a reason to publish.
	corruptFailures := 0
	for _, bad := range corpus.Corrupt {
		_, issues, perr := media.ParseFile(bad)
		if perr != nil {
			corruptFailures++
			continue
		}
		if !issues.Fatal() {
			fmt.Fprintf(stderr, "mediad demo: corrupt sample %s was accepted\n", bad)
			return 1
		}
		corruptFailures++
		for _, is := range issues {
			if is.Severity.String() == "fatal" {
				fmt.Fprintf(stderr, "corrupt input: %s\n", is.Error())
			}
		}
	}

	rep, err := renderReport(res, isStop, stopped, corruptFailures, len(corpus.Corrupt), corpus)
	if err != nil {
		fmt.Fprintf(stderr, "mediad demo: %v\n", err)
		return 1
	}
	out, err := openReport(*report, stdout, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "mediad demo: %v\n", err)
		return 1
	}
	defer out.Close()
	if err := rep.write(out); err != nil {
		fmt.Fprintf(stderr, "mediad demo: %v\n", err)
		return 1
	}
	if isStop {
		return 0
	}
	return 0
}

// runCheck re-parses one or more inputs and reports defects, without building
// a manifest.
func runCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(stderr, "mediad check: at least one input path is required")
		return 2
	}
	failed := false
	for _, path := range fs.Args() {
		_, issues, err := media.ParseFile(path)
		if err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", path, err)
			failed = true
			continue
		}
		for _, is := range issues.Sorted() {
			fmt.Fprintln(stdout, is.Error())
		}
		if issues.Fatal() {
			fmt.Fprintf(stdout, "%s: rejected\n", path)
			failed = true
		} else {
			fmt.Fprintf(stdout, "%s: ok\n", path)
		}
	}
	if failed {
		return 1
	}
	return 0
}

// sha256Digest is rendered by the report as manifest_sha256.
type report struct {
	stopped         bool
	committed       int
	corruptRejected int
	corruptTotal    int
	res             *pipeline.JobResult
	corpus          demo.Corpus
}

func renderReport(res *pipeline.JobResult, stopped bool, e pipeline.ErrStopped, rejected, total int, c demo.Corpus) (*report, error) {
	if res == nil {
		return nil, errors.New("no job result to report")
	}
	return &report{stopped: stopped, committed: e.Committed, corruptRejected: rejected, corruptTotal: total, res: res, corpus: c}, nil
}

// write emits the human-readable report followed by a stable JSON block.
func (r *report) write(w io.Writer) error {
	m := r.res.Manifest
	if r.stopped {
		fmt.Fprintf(w, "status=stopped committed_chunks=%d\n", r.committed)
		fmt.Fprintf(w, "resume with the same command without --stop-after-chunks\n")
		return nil
	}
	if m == nil {
		return errors.New("no manifest was published")
	}
	s := m.Summary
	fmt.Fprintf(w, "status=ok\n")
	fmt.Fprintf(w, "av_sync_ms=%.3f\n", s.AVSyncMS)
	fmt.Fprintf(w, "loss_recovery_rate=%.4f\n", s.LossRecovery)
	fmt.Fprintf(w, "latency_p95_ms=%.3f\n", s.LatencyP95MS)
	fmt.Fprintf(w, "aligned_segments=%d\n", s.AlignedSegments)
	fmt.Fprintf(w, "index_reused=%v\n", s.IndexReused)
	fmt.Fprintf(w, "manifest_sha256=%s\n", r.res.Digest)
	fmt.Fprintf(w, "frame_error_max=%.3f\n", s.MaxFrameError)
	fmt.Fprintf(w, "corrupt_rejected=%d/%d\n", r.corruptRejected, r.corruptTotal)
	if syncs := r.res.Sync.SyncSummary(); len(syncs) > 0 {
		fmt.Fprintf(w, "sync_by_track=%s\n", joinComma(syncs))
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(m)
}

func joinComma(xs []string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += ","
		}
		out += x
	}
	return out
}

func openReport(dest string, stdout, stderr io.Writer) (io.WriteCloser, error) {
	switch dest {
	case "", "stdout":
		return nopCloser{stdout}, nil
	case "stderr":
		return nopCloser{stderr}, nil
	}
	f, err := os.Create(dest)
	if err != nil {
		return nil, err
	}
	return f, nil
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// workdir prepares the scratch directory. A user-provided directory is left in
// place; a temporary one is removed on exit.
func workdir(dir string) (string, func(), error) {
	if dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", func() {}, err
		}
		return dir, func() {}, nil
	}
	t, err := os.MkdirTemp("", "mediad-demo-*")
	if err != nil {
		return "", func() {}, err
	}
	return t, func() { os.RemoveAll(t) }, nil
}
