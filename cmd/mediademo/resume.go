package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"mediakernel/internal/fault"
	"mediakernel/internal/pipeline"
)

func cmdResume(args []string) error {
	dir := ""
	input := ""
	interruptAfter := -1
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--dir":
			if i+1 >= len(args) {
				return fault.New(fault.CodeBadArgument, "--dir needs a value")
			}
			dir = args[i+1]
			i++
		case "--input":
			if i+1 >= len(args) {
				return fault.New(fault.CodeBadArgument, "--input needs a value")
			}
			input = args[i+1]
			i++
		case "--interrupt-after":
			if i+1 >= len(args) {
				return fault.New(fault.CodeBadArgument, "--interrupt-after needs a value")
			}
			n, err := parseInt64(args[i+1])
			if err != nil || n < 0 {
				return fault.New(fault.CodeBadArgument, "bad interrupt count %q", args[i+1])
			}
			interruptAfter = int(n)
			i++
		default:
			return fault.New(fault.CodeBadArgument, "unexpected argument %q", args[i])
		}
	}
	if dir == "" {
		return fault.New(fault.CodeBadArgument, "--dir is required")
	}
	good, err := resolveResumeInput(input, dir)
	if err != nil {
		return err
	}
	cfg := pipeline.Config{
		Object: good,
		Window: pipeline.Window{StartNum: 1, StartDen: 1, EndNum: 5, EndDen: 1},
	}
	if interruptAfter >= 0 {
		return runInterrupted(dir, cfg, interruptAfter)
	}
	return runResume(dir, cfg)
}

// resolveResumeInput locates the reference MP4: explicit --input wins, then
// the state dir itself, then its parent (the generated demo layout).
func resolveResumeInput(input, stateDir string) ([]byte, error) {
	candidates := []string{}
	if input != "" {
		candidates = append(candidates, input)
	}
	candidates = append(candidates,
		filepath.Join(stateDir, goodName),
		filepath.Join(filepath.Dir(stateDir), goodName))
	var lastErr error
	for _, p := range candidates {
		b, err := os.ReadFile(p)
		if err == nil {
			return b, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// runInterrupted executes only the first N nodes to simulate a crash.
func runInterrupted(stateDir string, cfg pipeline.Config, n int) error {
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return err
	}
	nodes, err := pipeline.Build(cfg)
	if err != nil {
		return err
	}
	if n > len(nodes) {
		return fault.New(fault.CodeBadArgument,
			"--interrupt-after %d exceeds node count %d", n, len(nodes))
	}
	sched, err := pipeline.NewScheduler(stateDir, 1)
	if err != nil {
		return err
	}
	if _, err := sched.Run(nodes[:n], nil); err != nil {
		return err
	}
	fmt.Printf("interrupted after %d node(s); state persisted under %s\n", n, stateDir)
	return nil
}

func runResume(stateDir string, cfg pipeline.Config) error {
	// Full reference run in an isolated state directory.
	fullDir, err := os.MkdirTemp("", "mediademo-full-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(fullDir)
	fullStart := time.Now()
	full, err := pipeline.Run(cfg, fullDir, 2)
	fullElapsed := time.Since(fullStart)
	if err != nil {
		return err
	}
	// Resumed run reusing the interrupted state.
	resumeStart := time.Now()
	rep, err := pipeline.Run(cfg, stateDir, 2)
	resumeElapsed := time.Since(resumeStart)
	if err != nil {
		return err
	}
	if rep.SHA256 != full.SHA256 {
		return fault.New(fault.CodeChecksumMismatch,
			"resume sha256 %s != full run %s", rep.SHA256, full.SHA256)
	}
	fmt.Printf("resume_elapsed_ms=%d full_elapsed_ms=%d reused_nodes=%d sha256=%s\n",
		resumeElapsed.Milliseconds(), fullElapsed.Milliseconds(), rep.Reused, rep.SHA256)
	return nil
}
