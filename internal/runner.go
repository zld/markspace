package internal

import (
	"fmt"
	"sort"
	"strings"

	"mediapack/internal/fixture"
)

// DemoConfig is the parsed command-line configuration for one demo run.
type DemoConfig struct {
	Seed            int64
	RangeMs         int64
	Representations []string
	Inject          []fixture.FaultKind
	InterruptRep    string
	InterruptAfter  int // number of high/named-rep segments completed before stop
	Resume          bool
	MetadataVer     string
}

// DemoSummary is the JSON document printed by the command entry point.
type DemoSummary struct {
	Seed               int64             `json:"seed"`
	RangeMs            int64             `json:"range_ms"`
	Faults             int               `json:"faults"`
	FirstBadOffset     int64             `json:"first_bad_offset"`
	PrecisionBytes     int               `json:"precision_bytes"`
	ResumeMs           int64             `json:"resume_ms"`
	ReusedSegments     int               `json:"reused_segments"`
	BoundaryDeltaTicks uint64            `json:"boundary_delta_ticks"`
	OutputSHA256       map[string]string `json:"output_sha256"`
	ManifestSHA256     string            `json:"manifest_sha256"`
	ExitCode           int               `json:"exit_code"`
	FaultCodes         []string          `json:"fault_codes"`
}

// memPacker is an in-memory Packer used by the demo so no decoded media is
// ever touched: a verified segment is materialized as its exact input bytes.
type memPacker struct {
	outputs map[string][]byte
	calls   []string
}

func newMemPacker() *memPacker {
	return &memPacker{outputs: map[string][]byte{}}
}

func (m *memPacker) Pack(rep, inPath string, data []byte) (string, []byte, error) {
	m.outputs[inPath] = append([]byte(nil), data...)
	m.calls = append(m.calls, inPath)
	return inPath, m.outputs[inPath], nil
}

// RunDemo executes the full fixture -> scan -> interrupt -> resume -> verify
// pipeline and returns the printed summary plus the manifest and any terminal
// error. A non-nil error means input or boundary verification failed and the
// caller must exit non-zero.
func RunDemo(cfg DemoConfig) (*DemoSummary, *Manifest, error) {
	reps := pickReps(cfg.Representations)
	bundle := fixture.Generate(cfg.Seed, cfg.RangeMs, reps, cfg.Inject)

	scanner := NewScanner()
	ix := NewSegmentIndex()
	packer := newMemPacker()

	inputs, sources, expectedFP, fpByFile := buildInputs(bundle)
	scan := scanner.Scan(inputs)
	indexSegments(ix, scan, reps, cfg.MetadataVer)

	// Phase 1: interrupted run. Only segments before the interrupt cutoff of
	// the named representation are completed; the state afterwards mirrors a
	// packaging process killed mid-group.
	applyInterrupt(ix, cfg, scan)

	// Phase 2: resume (or the equivalent single pass when --resume is absent).
	report, recoverFaults := Recover(ix, scan, expectedFP, sources, packer)

	excluded := map[string]bool{}
	// Every file carrying any scanner-level fault (gap, backstep, truncation)
	// or checksum fault is excluded from boundary cross-checking: its
	// timestamps or bytes are already proven invalid.
	for _, f := range scan.Faults {
		excluded[f.File] = true
	}
	for _, f := range recoverFaults {
		excluded[f.File] = true
	}
	boundaries, boundaryFaults := VerifyBoundaries(scan.Reps, excluded)
	allFaults := sortFaults(append(append([]*TraceError{}, recoverFaults...), boundaryFaults...))

	stamp := fmt.Sprintf("seed-%d", cfg.Seed)
	manifest := BuildManifest(bundleGroupFP(bundle), stamp, allFaults, fpByFile, report)
	raw, manifestHash := manifest.MustRender()
	_ = raw

	maxDelta := uint64(0)
	for _, br := range boundaries {
		if br.DeltaTicks > maxDelta {
			maxDelta = br.DeltaTicks
		}
	}

	summary := &DemoSummary{
		Seed: cfg.Seed, RangeMs: cfg.RangeMs,
		Faults:             len(manifest.Entries),
		FirstBadOffset:     scan.FirstBad,
		PrecisionBytes:     maxTfdtWidth(bundle),
		ResumeMs:           resumePositionMs(ix, cfg),
		ReusedSegments:     report.ReusedTotal,
		BoundaryDeltaTicks: maxDelta,
		OutputSHA256:       report.OutputSHA,
		ManifestSHA256:     manifestHash,
		FaultCodes:         faultCodes(manifest.Entries),
	}
	if len(allFaults) > 0 || maxDelta > BoundaryToleranceTicks {
		summary.ExitCode = 1
		return summary, manifest, fmt.Errorf("verification failed with %d fault(s)", len(allFaults))
	}
	summary.ExitCode = 0
	return summary, manifest, nil
}

func pickReps(names []string) []fixture.RepSpec {
	all := fixture.DefaultReps()
	if len(names) == 0 {
		return all
	}
	want := map[string]bool{}
	for _, n := range names {
		want[strings.TrimSpace(n)] = true
	}
	var out []fixture.RepSpec
	for _, r := range all {
		if want[r.Name] {
			out = append(out, r)
		}
	}
	return out
}

func buildInputs(b *fixture.Bundle) ([]SegmentInput, map[string][]byte, map[string]string, map[string]string) {
	var inputs []SegmentInput
	sources := map[string][]byte{}
	expectedFP := map[string]string{}
	fpByFile := map[string]string{}
	scales := map[string]uint32{}
	for _, init := range b.Inits {
		scales[init.Rep.Name] = init.Rep.Timescale
	}
	for _, s := range b.Segments {
		inputs = append(inputs, SegmentInput{
			Rep: s.Rep.Name, File: s.Name, Index: s.Index,
			Data: s.Data, Timescale: scales[s.Rep.Name],
			ExpectedPayloadFP: s.Checksum,
		})
		sources[s.Name] = s.Data
		expectedFP[s.Name] = s.Checksum
		fpByFile[s.Name] = ContentFingerprint(s.Data)
	}
	return inputs, sources, expectedFP, fpByFile
}

func indexSegments(ix *SegmentIndex, scan *ScanResult, reps []fixture.RepSpec, metaVer string) {
	enc := map[string]Encapsulation{}
	for _, r := range reps {
		enc[r.Name] = Encapsulation{
			Timescale: r.Timescale, TfdtBytes: tfdtW(r),
			TrackID: r.TrackID, Container: "cmaf",
		}
	}
	for _, rs := range scan.Reps {
		for _, rec := range rs.Records {
			state := StateIndexed
			if rec.Truncated {
				state = StateFaulted
			}
			ix.Upsert(IndexEntry{
				Rep: rec.Rep, Path: rec.File, Index: rec.Index,
				Sequence: rec.Sequence, State: state,
				ContentFP: rec.ContentFP, PayloadFP: rec.PayloadFP,
				Encapsulation: enc[rec.Rep], MetadataVersion: metaVer,
				StartTick: rec.Start.Ticks, EndTick: rec.End.Ticks,
			})
		}
	}
}

func tfdtW(r fixture.RepSpec) int {
	if r.TfdtV1 {
		return 8
	}
	return 4
}

// applyInterrupt marks the first cutoff segments as already completed so the
// resume path has real verified state to reuse. Segments at/after the cutoff
// stay indexed-but-not-completed, exactly like a killed packaging process.
func applyInterrupt(ix *SegmentIndex, cfg DemoConfig, scan *ScanResult) {
	if cfg.InterruptRep == "" || cfg.InterruptAfter <= 0 {
		return
	}
	for _, rs := range scan.Reps {
		if rs.Rep != cfg.InterruptRep {
			continue
		}
		for _, rec := range rs.Records {
			if rec.Index < cfg.InterruptAfter && !rec.Truncated {
				ix.SetState(rec.Rep, rec.File, StateCompleted)
			}
		}
	}
}

func resumePositionMs(ix *SegmentIndex, cfg DemoConfig) int64 {
	if cfg.InterruptRep == "" {
		return 0
	}
	last := ix.LastVerified(cfg.InterruptRep)
	if last == nil {
		return 0
	}
	return int64(last.EndTick * 1000 / SharedClockRate)
}

func maxTfdtWidth(b *fixture.Bundle) int {
	w := 0
	for _, s := range b.Segments {
		if s.TfdtBytes > w {
			w = s.TfdtBytes
		}
	}
	return w
}

func bundleGroupFP(b *fixture.Bundle) string {
	parts := make([]string, 0, len(b.Segments))
	for _, s := range b.Segments {
		parts = append(parts, s.Name+":"+ContentFingerprint(s.Data))
	}
	sort.Strings(parts)
	return MustMetadataFingerprint(parts)
}

func faultCodes(entries []ManifestEntry) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range entries {
		if !seen[string(e.Code)] {
			seen[string(e.Code)] = true
			out = append(out, string(e.Code))
		}
	}
	sort.Strings(out)
	return out
}
