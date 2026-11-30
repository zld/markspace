package model

import (
	"os"
	"path/filepath"
)

// RunReport is the terminal report of an idempotent remux run.
type RunReport struct {
	Recovered  bool        `json:"recovered"`
	Reused     bool        `json:"reused"`
	Published  int         `json:"published"` // number of products published THIS run
	Tracks     int         `json:"tracks"`
	Samples    int         `json:"samples"`
	TimeError  int64       `json:"time_error_ticks"`
	ByteError  int64       `json:"byte_error"`
	SourceSHA  string      `json:"source_sha256"`
	DerivedKey string      `json:"derived_key"`
	OutputSHA  string      `json:"output_sha256"`
	OutputPath string      `json:"output_path"`
	Manifest   *Manifest   `json:"-"`
	RTPRecords []RTPRecord `json:"-"`
}

// Pipeline bundles the fixed collaborators for one remux invocation.
type Pipeline struct {
	OutDir     string
	RTP        RTPConfig
	CrashPoint string
}

// Run executes the full, crash-safe pipeline:
//
//  1. demux the read-only source and hash it,
//  2. validate the explicit mapping,
//  3. compute the content-derived key,
//  4. short-circuit when a committed product already exists (reuse),
//  5. recover a product published before a previous crash (verify, then
//     commit state without re-publishing),
//  6. otherwise remux to a temp file, fsync, atomically publish, optionally
//     inject a crash, write the manifest and commit state.
//
// Incomplete temp files are never treated as products: only an atomic rename
// creates a publishable file, and recovery re-hashes the published file.
func (p *Pipeline) Run(srcPath string, spec *MappingSpec) (*RunReport, error) {
	tracks, sum, err := Demux(srcPath)
	if err != nil {
		return nil, err
	}
	mapped, err := ValidateMapping(spec, tracks)
	if err != nil {
		return nil, err
	}
	cfg := struct {
		Timescale uint32 `json:"target_timescale"`
	}{spec.TargetTimescale}
	key := DerivedKey(*sum, spec.Rules, cfg)

	store, err := NewStore(p.OutDir)
	if err != nil {
		return nil, err
	}
	outName := key[:16] + ".mov"
	outPath := filepath.Join(p.OutDir, outName)

	existing, err := store.Get(key)
	if err != nil {
		return nil, err
	}
	if existing != nil && existing.Status == StateCommitted {
		return p.reuseReport(existing, sum, key, outPath, mapped)
	}

	// Recovery path: a published-but-uncommitted product from a crashed run.
	if published := findPublishedFile(p.OutDir, outName); published != "" {
		return p.recover(srcPath, sum, spec, key, published, outPath, store, mapped)
	}

	// Fresh publish.
	res, err := Remux(srcPath, mapped, spec, outPath)
	if err != nil {
		return nil, err
	}
	if p.CrashPoint == CrashAfterPublish {
		// Product is durably published; state is intentionally not committed.
		return nil, &crashError{Stage: CrashAfterPublish}
	}
	manifest, records, err := p.finalize(sum, spec, key, outName, outPath, res, store, mapped)
	if err != nil {
		return nil, err
	}
	return &RunReport{
		Published: 1, Tracks: len(res.Tracks), Samples: len(res.Samples),
		TimeError: res.MaxTimeErrorTicks, ByteError: res.ByteError,
		SourceSHA: sum.FileSHA256, DerivedKey: key, OutputSHA: res.OutputSHA,
		OutputPath: outPath, Manifest: manifest, RTPRecords: records,
	}, nil
}

// crashError implements error and carries the stage for the CLI.
type crashError struct{ Stage string }

func (e *crashError) Error() string { return "injected crash at stage=" + e.Stage }

// CrashStage extracts the stage from an injected-crash error, or "".
func CrashStage(err error) string {
	if c, ok := err.(*crashError); ok {
		return c.Stage
	}
	return ""
}

// IsCrash reports whether err is an injected crash.
func IsCrash(err error) bool { _, ok := err.(*crashError); return ok }

// findPublishedFile returns the product path only when a fully named output
// file exists; stray temp files are ignored.
func findPublishedFile(dir, name string) string {
	p := filepath.Join(dir, name)
	if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
		return p
	}
	return ""
}

func (p *Pipeline) finalize(sum *SourceSummary, spec *MappingSpec, key, outName, outPath string,
	res *RemuxResult, store *Store, mapped []MappedTrack) (*Manifest, []RTPRecord, error) {
	manifest := BuildManifest(key, outName, *sum, spec, res)
	if _, err := WriteManifest(p.OutDir, manifest); err != nil {
		return nil, nil, err
	}
	records, err := BuildRTPRecords(mapped, res, p.RTP)
	if err != nil {
		return nil, nil, err
	}
	if err := store.Commit(&ProductState{
		DerivedKey: key, Status: StateCommitted, OutputFile: outName,
		OutputSHA: res.OutputSHA, OutputSize: res.OutputSize,
		Manifest: manifest.ManifestSHA256,
	}); err != nil {
		return nil, nil, err
	}
	return manifest, records, nil
}

// recover verifies an already-published file and commits its state without
// publishing again. It re-runs the remux from the original read-only source
// into a throwaway temp file and compares that against the on-disk product,
// so a truncated or replaced product is detected rather than trusted.
func (p *Pipeline) recover(srcPath string, sum *SourceSummary, spec *MappingSpec, key, published, outPath string,
	store *Store, mapped []MappedTrack) (*RunReport, error) {
	// Re-hash the on-disk product.
	f, err := os.Open(published)
	if err != nil {
		return nil, NewFault(CodeIO, StageRecover, 0, "open published product: %v", err)
	}
	sha, size, err := HashFile(f)
	f.Close()
	if err != nil {
		return nil, err
	}
	// Re-derive the expected product from the original source, never
	// overwriting the published file.
	tmpPath := filepath.Join(p.OutDir, ".verify-"+key[:16]+".mov")
	defer os.Remove(tmpPath)
	res, err := Remux(srcPath, mapped, spec, tmpPath)
	if err != nil {
		return nil, err
	}
	tmpSHA, _, err := HashFile(mustOpen(tmpPath))
	if err != nil {
		return nil, err
	}
	if tmpSHA != sha || res.OutputSize != size {
		return nil, NewFault(CodeHashMismatch, StageRecover, 0,
			"published product sha=%s size=%d does not match remux plan sha=%s size=%d",
			sha, size, tmpSHA, res.OutputSize)
	}
	manifest, records, err := p.finalize(sum, spec, key, filepath.Base(published), outPath, res, store, mapped)
	if err != nil {
		return nil, err
	}
	return &RunReport{
		Recovered: true, Published: 0, Tracks: len(res.Tracks), Samples: len(res.Samples),
		TimeError: res.MaxTimeErrorTicks, ByteError: res.ByteError,
		SourceSHA: sum.FileSHA256, DerivedKey: key, OutputSHA: sha,
		OutputPath: published, Manifest: manifest, RTPRecords: records,
	}, nil
}

func (p *Pipeline) reuseReport(ps *ProductState, sum *SourceSummary, key, outPath string,
	mapped []MappedTrack) (*RunReport, error) {
	// Even on reuse, confirm the committed file is still byte-identical.
	sha, _, err := HashFile(mustOpen(outPath))
	if err != nil {
		return nil, NewFault(CodeHashMismatch, StageRecover, 0, "reused product unreadable: %v", err)
	}
	if sha != ps.OutputSHA {
		return nil, NewFault(CodeHashMismatch, StageRecover, 0,
			"reused product changed: state=%s disk=%s", ps.OutputSHA, sha)
	}
	manifestPath := filepath.Join(p.OutDir, ManifestName)
	manifest, err := LoadManifest(manifestPath)
	if err != nil {
		return nil, err
	}
	records, err := BuildRTPRecords(mapped, &RemuxResult{
		Tracks: manifest.Tracks, Samples: manifest.Samples,
		MaxTimeErrorTicks: manifest.TimeErrorTicks, ByteError: manifest.ByteError,
	}, p.RTP)
	if err != nil {
		return nil, err
	}
	return &RunReport{
		Reused: true, Published: 0, Tracks: len(manifest.Tracks),
		Samples: len(manifest.Samples), TimeError: manifest.TimeErrorTicks,
		ByteError: manifest.ByteError, SourceSHA: sum.FileSHA256, DerivedKey: key,
		OutputSHA: sha, OutputPath: outPath, Manifest: manifest, RTPRecords: records,
	}, nil
}
