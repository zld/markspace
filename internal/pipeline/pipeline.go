// Package pipeline orchestrates every subsystem into one resumable
// correction run: discovery, fingerprinting, cache/index reconciliation,
// bounded rendering, deterministic merging and atomic commit. The
// renderer is an interface so unit tests can inject a deterministic fake
// instead of invoking FFmpeg.
package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"sort"

	"continuity/internal/fault"
	"continuity/internal/fingerprint"
	"continuity/internal/index"
	"continuity/internal/clock"
	"continuity/internal/merge"
	"continuity/internal/plan"
	"continuity/internal/probe"
	"continuity/internal/safe"
	"continuity/internal/switchrec"
)

// Renderer abstracts the media-processing backend.
type Renderer interface {
	Adjust(ctx context.Context, input, output string, targetKbps int, codec string) (*RenderOutcome, error)
	PSNR(ctx context.Context, reference, distorted string) (float64, error)
}

// RenderOutcome is the renderer-neutral result of one transcode.
type RenderOutcome struct {
	Size       int64
	DurationMs float64
	ActualKbps int
}

// Config controls a run.
type Config struct {
	InputDir   string
	OutDir     string
	TargetKbps int
	Workers    int
	Overlap    merge.OverlapPolicy
	Codec      string
	Resume     bool
}

// Segment is the in-flight representation of one input file.
type Segment struct {
	ID         string
	SourcePath string
	RelName    string
	Probe      *probe.File
	FP         fingerprint.Fingerprint
	OutputName string
	// SwitchAnchor is the explicit RTP-derived anchor (seconds as a
	// rational) when this segment begins a backup source. Nil for the
	// primary segment, which starts at the timeline origin.
	SwitchAnchor *clock.Rat
}

// discover lists the timestamped media segments in inputDir in a stable
// order, rejecting anything outside the root or with an odd extension.
func discover(inputDir string) ([]string, error) {
	entries, err := os.ReadDir(inputDir)
	if err != nil {
		return nil, fault.WithPath(err, inputDir)
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := filepath.Ext(e.Name())
		switch ext {
		case ".mp4", ".mov":
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	out := make([]string, 0, len(names))
	for _, n := range names {
		p, err := safe.Join(inputDir, n)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// fingerprintAll computes a fresh fingerprint for every segment.
func fingerprintAll(paths []string) (map[string]fingerprint.Fingerprint, error) {
	out := make(map[string]fingerprint.Fingerprint, len(paths))
	for _, p := range paths {
		fp, err := fingerprint.OfFile(p)
		if err != nil {
			return nil, err
		}
		out[p] = *fp
	}
	return out, nil
}

// reconcile applies fresh fingerprints to the journal and reports which
// segment ids changed at the content vs structural level.
func reconcile(j *index.Journal, fresh map[string]fingerprint.Fingerprint,
	known map[string]string) (contentStale, structuralStale []string, err error) {

	byID := make(map[string]fingerprint.Fingerprint, len(fresh))
	for path, fp := range fresh {
		id := known[path]
		if id == "" {
			id = segmentID(path)
		}
		byID[id] = fp
	}
	return j.Reconcile(byID)
}

// segmentID derives a stable id from the file base name.
func segmentID(path string) string {
	base := filepath.Base(path)
	ext := filepath.Ext(base)
	return base[:len(base)-len(ext)]
}

// loadSwitchRecord reads the optional RTP switch record.
func loadSwitchRecord(inputDir string) (*switchrec.Record, error) {
	p, err := safe.Join(inputDir, "switch.rtp")
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fault.WithPath(err, p)
	}
	defer f.Close()
	return switchrec.Parse(f, 90000)
}

// paramsHash canonicalizes the run parameters for cache/journal keys.
func paramsHash(cfg Config) string {
	return index.HashParams(plan.Params{
		TargetKbps: cfg.TargetKbps,
		Workers:    cfg.Workers,
		Overlap:    string(cfg.Overlap),
		Codec:      cfg.Codec,
	})
}
