package main

import (
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"

	"archive-lab/internal/fixture"
	"archive-lab/internal/media"
)

type commonFlags struct {
	stateDir  string
	targetBps int64
	maxBps    int64
	minPSNR   float64
	budgetMs  int64
}

func bindCommonFlags(fs *flag.FlagSet, c *commonFlags) {
	fs.StringVar(&c.stateDir, "state-dir", ".archive-lab/state", "state directory for indexes and cache")
	fs.Int64Var(&c.targetBps, "target-bps", 0, "target output bitrate in bps")
	fs.Int64Var(&c.maxBps, "max-bps", 0, "maximum acceptable bitrate in bps")
	fs.Float64Var(&c.minPSNR, "min-psnr", 0, "minimum acceptable PSNR in dB")
	fs.Int64Var(&c.budgetMs, "budget-ms", 0, "processing budget in milliseconds")
}

func (c commonFlags) toOptions(input string) (runOptions, error) {
	opts := runOptions{
		input: input, stateDir: c.stateDir, targetBps: c.targetBps,
		maxBps: c.maxBps, minPSNR: c.minPSNR, budgetMs: c.budgetMs,
	}
	if opts.targetBps <= 0 || opts.maxBps <= 0 || opts.budgetMs <= 0 {
		return opts, errors.New("target-bps, max-bps and budget-ms must be positive")
	}
	return opts, nil
}

func parseRunFlags(args []string) (runOptions, error) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	var common commonFlags
	input := fs.String("input", "", "path to the local HLS/DASH manifest")
	bindCommonFlags(fs, &common)
	if err := fs.Parse(args); err != nil {
		return runOptions{}, err
	}
	if *input == "" {
		return runOptions{}, errors.New("--input is required")
	}
	abs, err := filepath.Abs(*input)
	if err != nil {
		return runOptions{}, err
	}
	return common.toOptions(abs)
}

func isLocatableErr(err error) (string, bool) {
	if le, ok := media.AsLocatable(err); ok {
		return le.Loc.String(), true
	}
	return "", false
}

// copyTree replaces dst with a fresh copy of src so the recovery stages
// always target the same manifest path while content changes underneath it.
func copyTree(src, dst string) error {
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode())
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
}

// fixtureRoot resolves the generated fixture root used by recover. The
// generated cases live under a conventional sibling directory by default;
// ARCHIVE_LAB_FIXTURE_ROOT overrides it for tests.
func fixtureRoot(args []string) string {
	if v := os.Getenv("ARCHIVE_LAB_FIXTURE_ROOT"); v != "" {
		return v
	}
	return filepath.Join(".tmp", "cases")
}

var _ = fixture.PlaylistName
