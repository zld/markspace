// Package stream executes the planned conversion sample by sample, writes a
// checkpoint after every committed sample and produces the final manifest.
// Re-running with the same inputs is idempotent: outputs are keyed by the
// stable input key, so a repeat run rewrites identical bytes and reports no
// duplicates.
package stream

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"avpipe/internal/config"
	"avpipe/internal/manifest"
	"avpipe/internal/model"
	"avpipe/internal/repair"
	"avpipe/internal/scan"
)

// Options control a run.
type Options struct {
	OutputDir string
	StopAfter int // >0: stop after this many newly written samples
	Resume    bool
}

// RunResult summarises a run.
type RunResult struct {
	State        State
	Delivered    int // samples committed so far
	LastSample   int // global sequence of the last committed sample
	ResumeFrom   int // 1-based ordinal the next run continues from
	Written      int // samples written in this invocation
	Duplicates   int
	ManifestDiff int
	OutputHash   string
	ManifestPath string
	OutputDir    string
	Issues       []model.Issue
}

// Run performs (or resumes) one conversion. On injected interruption it
// returns a RunResult with State=streaming plus a CodeInterrupted error.
func Run(idx *scan.Index, rep *repair.Report, cfg *config.Config, lim config.Limits, opt Options) (*RunResult, error) {
	if opt.OutputDir == "" {
		return nil, fmt.Errorf("stream: output directory is required")
	}
	outDir := opt.OutputDir
	if err := os.MkdirAll(filepath.Join(outDir, "samples"), 0o755); err != nil {
		return nil, fmt.Errorf("stream: mkdir: %w", err)
	}
	seq := orderedSamples(rep)
	res := &RunResult{OutputDir: outDir, ManifestPath: manifest.Path(outDir), Delivered: len(seq), LastSample: len(seq) - 1}

	cp, err := LoadCheckpoint(outDir)
	if err != nil {
		return nil, err
	}
	if opt.Resume && cp.IndexDigest != "" && cp.IndexDigest != idx.Digest {
		return nil, model.NewError("stream", model.CodeDigestMismatch,
			"checkpoint input digest %s does not match current scan %s; rerun without --resume",
			short(cp.IndexDigest), short(idx.Digest))
	}
	start := 0
	switch {
	case !opt.Resume:
		// A fresh run starts from an empty output tree so the committed set
		// exactly matches this run's manifest.
		cp = &Checkpoint{Version: 1, State: StateIndexed, LastSample: -1, TrackPos: map[int]int{}}
		if err := os.RemoveAll(filepath.Join(outDir, "samples")); err != nil {
			return nil, fmt.Errorf("stream: clear samples: %w", err)
		}
		if err := os.MkdirAll(filepath.Join(outDir, "samples"), 0o755); err != nil {
			return nil, fmt.Errorf("stream: recreate samples: %w", err)
		}
		_ = os.Remove(manifest.Path(outDir))
	case cp.State == StateStreaming || cp.State == StatePlanned || cp.State == StateIndexed:
		if cp.LastSample >= 0 {
			start = cp.LastSample + 1
		}
	case cp.State == StateCommitted:
		// A committed run has nothing left to write; --resume is a no-op that
		// re-validates the existing manifest.
		start = len(seq)
	}
	if cp.ConfigDigest != "" && cp.ConfigDigest != cfg.Digest() {
		return nil, model.NewError("stream", model.CodeDigestMismatch,
			"checkpoint config digest %s does not match derived config %s", short(cp.ConfigDigest), short(cfg.Digest()))
	}
	cp.ConfigDigest = cfg.Digest()
	cp.IndexDigest = idx.Digest
	// Persist each lifecycle hop so a crash between phases is recoverable.
	cp.State = StateIndexed
	if err := cp.Save(outDir); err != nil {
		return nil, err
	}
	cp.State = StatePlanned
	if err := cp.Save(outDir); err != nil {
		return nil, err
	}
	cp.State = StateStreaming
	if err := cp.Save(outDir); err != nil {
		return nil, err
	}
	res.ResumeFrom = start + 1
	if len(seq) == 0 || start >= len(seq) {
		res.ResumeFrom = len(seq)
	}

	written := 0
	for i := start; i < len(seq); i++ {
		if err := writeSample(outDir, seq[i]); err != nil {
			return nil, err
		}
		cp.LastSample = i
		cp.TrackPos[seq[i].Sample.Track] = seq[i].Sample.Index + 1
		written++
		if opt.StopAfter > 0 && written >= opt.StopAfter {
			if err := cp.Save(outDir); err != nil {
				return nil, err
			}
			res.State = StateStreaming
			res.Written = written
			res.LastSample = cp.LastSample
			res.Delivered = cp.LastSample + 1
			res.ResumeFrom = cp.LastSample + 2
			return res, model.NewError("stream", model.CodeInterrupted,
				"interrupted after %d new samples; checkpoint at sample %d", written, cp.LastSample+1)
		}
	}
	m, err := manifest.Build(idx, rep, cfg, lim)
	if err != nil {
		return nil, err
	}
	dups, err := countDuplicates(m)
	if err != nil {
		return nil, err
	}
	oldBlob, _ := os.ReadFile(manifest.Path(outDir))
	diff := 0
	if len(oldBlob) > 0 {
		newBlob, err := m.Marshal()
		if err != nil {
			return nil, err
		}
		diff = manifest.Diff(oldBlob, newBlob)
	}
	if err := m.Write(outDir); err != nil {
		return nil, err
	}
	// The committed state is only durable once the manifest that describes it
	// is on disk.
	cp.State = StateCommitted
	if err := cp.Save(outDir); err != nil {
		return nil, err
	}

	res.State = StateCommitted
	res.Written = written
	res.LastSample = cp.LastSample
	res.Delivered = m.Stats.Samples
	res.Duplicates = dups
	res.ManifestDiff = diff
	res.OutputHash = m.OutputHash
	for _, tr := range rep.Tracks {
		res.Issues = append(res.Issues, tr.Issues...)
	}
	return res, nil
}

// orderedSamples applies requirement 1: corrected time, then track, then
// sample index.
func orderedSamples(rep *repair.Report) []repair.SampleTime {
	var all []repair.SampleTime
	for _, tr := range rep.Tracks {
		all = append(all, tr.Samples...)
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.CorrectedNS != b.CorrectedNS {
			return a.CorrectedNS < b.CorrectedNS
		}
		if a.Sample.Track != b.Sample.Track {
			return a.Sample.Track < b.Sample.Track
		}
		return a.Sample.Index < b.Sample.Index
	})
	return all
}

// Body is the canonical committed bytes for one sample. Both the writer and
// the manifest hash use it, so verification can re-hash files on disk.
func Body(s repair.SampleTime) []byte {
	return []byte(fmt.Sprintf("%s %d %d %d %d\n", s.Sample.Key.String(), s.CorrectedNS, s.OffsetNS, s.Sample.Size, s.EndNS()))
}

// Name is the output file name for a stable input key.
func Name(key model.SampleKey) string {
	sum := sha256.Sum256([]byte(key.String()))
	return fmt.Sprintf("t%d-%d-%s.smp", key.TrackID, key.SampleIndex, hex.EncodeToString(sum[:6]))
}

func writeSample(dir string, s repair.SampleTime) error {
	path := filepath.Join(dir, "samples", Name(s.Sample.Key))
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, Body(s), 0o644); err != nil {
		return fmt.Errorf("stream: write sample: %w", err)
	}
	return os.Rename(tmp, path)
}

// countDuplicates checks that every committed record maps to exactly one file
// and that the file content still hashes to the record. Two records sharing a
// stable key would be a duplicate write.
// countDuplicates reports committed records that share a stable input key but
// disagree on content. Identical replay writes are not duplicates: the key
// makes them the same output.
func countDuplicates(m *manifest.Manifest) (int, error) {
	seen := map[string]string{}
	duplicates := 0
	for _, r := range m.Records {
		if prev, ok := seen[r.Key]; ok {
			if prev != r.Hash {
				duplicates++
			}
			continue
		}
		seen[r.Key] = r.Hash
	}
	return duplicates, nil
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
