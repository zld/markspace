// Package report builds the deterministic manifest that every run emits.
// Canonicalisation rules: all slices are sorted by stable keys, no wall-clock
// timestamps appear in the digest-bearing body, and floats are rounded to a
// fixed precision before marshalling. Two runs over unchanged inputs
// therefore produce byte-identical manifests and identical digests.
package report

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"

	"archivectl/internal/asset"
	"archivectl/internal/clock"
)

// SchemaVersion is bumped whenever the manifest shape changes.
const SchemaVersion = "manifest/2"

// ErrorRecord is one cross-module error captured for the report.
type ErrorRecord struct {
	Module    string `json:"module"`
	Code      string `json:"code"`
	Offset    int64  `json:"offset"`
	Line      int    `json:"line,omitempty"`
	Detail    string `json:"detail"`
	Recovered bool   `json:"recovered"`
	Stage     string `json:"stage,omitempty"`
}

// InputRecord is one input asset's provenance in the manifest.
type InputRecord struct {
	Path     string            `json:"path"`
	Role     string            `json:"role"`
	Size     int64             `json:"size"`
	Fingerpr asset.Fingerprint `json:"fingerprint"`
}

// CueRecord is a parsed subtitle cue in the manifest.
type CueRecord struct {
	VersionID string   `json:"version_id"`
	Index     int      `json:"index"`
	StartNs   int64    `json:"start_ns"`
	EndNs     int64    `json:"end_ns"`
	Text      []string `json:"text"`
	Digest    string   `json:"digest"`
}

// SelectionRecord binds a chosen version span to its report form.
type SelectionRecord struct {
	Kind      string `json:"kind"`
	StartNs   int64  `json:"start_ns"`
	EndNs     int64  `json:"end_ns"`
	VersionID string `json:"version_id"`
	Digest    string `json:"digest"`
	Source    string `json:"source"`
}

// ConflictRecord is a same-interval digest disagreement.
type ConflictRecord struct {
	Kind     string `json:"kind"`
	StartNs  int64  `json:"start_ns"`
	EndNs    int64  `json:"end_ns"`
	A        string `json:"a_version"`
	B        string `json:"b_version"`
	DigestA  string `json:"digest_a"`
	DigestB  string `json:"digest_b"`
	Resolved bool   `json:"resolved"`
	Chosen   string `json:"chosen,omitempty"`
	Rule     string `json:"rule,omitempty"`
}

// MissingRecord is a gap in a program's track coverage.
type MissingRecord struct {
	Kind    string `json:"kind"`
	StartNs int64  `json:"start_ns"`
	EndNs   int64  `json:"end_ns"`
	Detail  string `json:"detail"`
}

// ProgramRecord is the merged view of one program.
type ProgramRecord struct {
	Key         string            `json:"key"`
	SpanStartNs int64             `json:"span_start_ns"`
	SpanEndNs   int64             `json:"span_end_ns"`
	Complete    bool              `json:"complete"`
	Selections  []SelectionRecord `json:"selections"`
	Conflicts   []ConflictRecord  `json:"conflicts"`
	Missing     []MissingRecord   `json:"missing"`
	Roles       []string          `json:"roles"`
	// Metrics are per-program readings; manifest-level Metrics holds the
	// conservative aggregate across programs.
	Metrics  MetricsRecord    `json:"metrics"`
	Coverage []CoverageRecord `json:"coverage"`
}

// CoverageRecord reports per-track time coverage for a program.
type CoverageRecord struct {
	Kind        string  `json:"kind"`
	CoveredNs   int64   `json:"covered_ns"`
	ProgramNs   int64   `json:"program_ns"`
	CoveragePct float64 `json:"coverage_pct"`
}

// MetricsRecord quantifies the measurable quality targets.
type MetricsRecord struct {
	TargetBps        float64 `json:"target_bps"`
	ActualBps        float64 `json:"actual_bps"`
	BitrateDeltaPct  float64 `json:"bitrate_delta_pct"`
	PSNRDb           float64 `json:"psnr_db"`
	AlignmentErrorMs float64 `json:"alignment_error_ms"`
	BitrateOK        bool    `json:"bitrate_ok"`
	PSNROK           bool    `json:"psnr_ok"`
	AlignmentOK      bool    `json:"alignment_ok"`
}

// CacheStatsRecord reports cache reuse.
type CacheStatsRecord struct {
	Hits             int   `json:"hits"`
	Misses           int   `json:"misses"`
	SourceMismatches int   `json:"source_mismatches"`
	DigestMismatches int   `json:"digest_mismatches"`
	ProcessorChanges int   `json:"processor_changes"`
	Invalidated      int   `json:"invalidated"`
	Entries          int   `json:"entries"`
	Bytes            int64 `json:"bytes"`
}

// RecoveryRecord documents resumption and rollback.
type RecoveryRecord struct {
	Resumed       bool     `json:"resumed"`
	ResumeFrom    string   `json:"resume_from,omitempty"`
	LastComplete  string   `json:"last_complete,omitempty"`
	Skipped       []string `json:"skipped,omitempty"`
	Rerun         []string `json:"rerun,omitempty"`
	PartialCount  int      `json:"partial_count"`
	StagingPurged int      `json:"staging_purged"`
	RolledBack    bool     `json:"rolled_back"`
	RollbackFrom  string   `json:"rollback_from,omitempty"`
	RollbackTo    string   `json:"rollback_to,omitempty"`
	RollbackOK    bool     `json:"rollback_ok"`
	RollbackErr   string   `json:"rollback_error,omitempty"`
}

// Manifest is the complete, digestable run record.
type Manifest struct {
	Schema        string           `json:"schema"`
	Processor     string           `json:"processor"`
	RunID         string           `json:"run_id"`
	WorkDir       string           `json:"work_dir"`
	Case          string           `json:"case"`
	Inputs        []InputRecord    `json:"inputs"`
	Cues          []CueRecord      `json:"cues"`
	Programs      []ProgramRecord  `json:"programs"`
	Errors        []ErrorRecord    `json:"errors"`
	Metrics       MetricsRecord    `json:"metrics"`
	Cache         CacheStatsRecord `json:"cache"`
	Recovery      RecoveryRecord   `json:"recovery"`
	MissingCount  int              `json:"missing_count"`
	ConflictCount int              `json:"conflict_count"`
	Unresolved    int              `json:"unresolved_conflict_count"`
	HalfBuilt     int              `json:"half_built_count"`
	ExitCode      int              `json:"exit_code"`
	Notes         []string         `json:"notes,omitempty"`
}

// Canonicalise sorts every digest-bearing slice into a stable order.
func (m *Manifest) Canonicalise() {
	sort.SliceStable(m.Inputs, func(i, j int) bool {
		if m.Inputs[i].Role != m.Inputs[j].Role {
			return m.Inputs[i].Role < m.Inputs[j].Role
		}
		return m.Inputs[i].Path < m.Inputs[j].Path
	})
	sort.SliceStable(m.Cues, func(i, j int) bool {
		if m.Cues[i].VersionID != m.Cues[j].VersionID {
			return m.Cues[i].VersionID < m.Cues[j].VersionID
		}
		if m.Cues[i].StartNs != m.Cues[j].StartNs {
			return m.Cues[i].StartNs < m.Cues[j].StartNs
		}
		return m.Cues[i].Index < m.Cues[j].Index
	})
	sort.SliceStable(m.Programs, func(i, j int) bool { return m.Programs[i].Key < m.Programs[j].Key })
	for i := range m.Programs {
		p := &m.Programs[i]
		sort.SliceStable(p.Selections, func(a, b int) bool {
			if p.Selections[a].Kind != p.Selections[b].Kind {
				return p.Selections[a].Kind < p.Selections[b].Kind
			}
			return p.Selections[a].StartNs < p.Selections[b].StartNs
		})
		sort.SliceStable(p.Conflicts, func(a, b int) bool {
			if p.Conflicts[a].Kind != p.Conflicts[b].Kind {
				return p.Conflicts[a].Kind < p.Conflicts[b].Kind
			}
			if p.Conflicts[a].StartNs != p.Conflicts[b].StartNs {
				return p.Conflicts[a].StartNs < p.Conflicts[b].StartNs
			}
			return p.Conflicts[a].A < p.Conflicts[b].A
		})
		sort.SliceStable(p.Missing, func(a, b int) bool {
			if p.Missing[a].Kind != p.Missing[b].Kind {
				return p.Missing[a].Kind < p.Missing[b].Kind
			}
			return p.Missing[a].StartNs < p.Missing[b].StartNs
		})
		sort.Strings(p.Roles)
		sort.SliceStable(p.Coverage, func(a, b int) bool { return p.Coverage[a].Kind < p.Coverage[b].Kind })
		for i := range p.Coverage {
			p.Coverage[i].CoveragePct = round3(p.Coverage[i].CoveragePct)
		}
	}
	sort.SliceStable(m.Errors, func(i, j int) bool {
		if m.Errors[i].Module != m.Errors[j].Module {
			return m.Errors[i].Module < m.Errors[j].Module
		}
		if m.Errors[i].Code != m.Errors[j].Code {
			return m.Errors[i].Code < m.Errors[j].Code
		}
		return m.Errors[i].Offset < m.Errors[j].Offset
	})
	sort.Strings(m.Notes)
	normaliseMetrics(&m.Metrics)
}

// normaliseMetrics rounds floats so platform FP noise cannot change digests.
func normaliseMetrics(m *MetricsRecord) {
	m.TargetBps = round2(m.TargetBps)
	m.ActualBps = round2(m.ActualBps)
	m.BitrateDeltaPct = round3(m.BitrateDeltaPct)
	m.PSNRDb = round3(m.PSNRDb)
	m.AlignmentErrorMs = round3(m.AlignmentErrorMs)
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

// digestView is the subset of the manifest that participates in the digest.
// Run-scoped and recovery-scoped fields are excluded so that a retried or
// resumed run over the same inputs still produces the same core digest.
type digestView struct {
	Schema        string          `json:"schema"`
	Processor     string          `json:"processor"`
	Inputs        []InputRecord   `json:"inputs"`
	Cues          []CueRecord     `json:"cues"`
	Programs      []ProgramRecord `json:"programs"`
	Errors        []ErrorRecord   `json:"errors"`
	Metrics       MetricsRecord   `json:"metrics"`
	MissingCount  int             `json:"missing_count"`
	ConflictCount int             `json:"conflict_count"`
	Unresolved    int             `json:"unresolved_conflict_count"`
	ExitCode      int             `json:"exit_code"`
}

// Digest returns the SHA-256 of the canonical core body.
func (m Manifest) Digest() (string, error) {
	m.Canonicalise()
	m.Normalise()
	view := digestView{
		Schema:        m.Schema,
		Processor:     m.Processor,
		Inputs:        m.Inputs,
		Cues:          m.Cues,
		Programs:      m.Programs,
		Errors:        m.Errors,
		Metrics:       m.Metrics,
		MissingCount:  m.MissingCount,
		ConflictCount: m.ConflictCount,
		Unresolved:    m.Unresolved,
		ExitCode:      m.ExitCode,
	}
	body, err := json.Marshal(view)
	if err != nil {
		return "", clock.Wrap(clock.CodeManifest, err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}

// JSON renders the full manifest (including run metadata) deterministically.
// Slices are emitted in empty rather than nil form so a manifest reloaded
// from disk digests identically to the one that wrote it.
func (m Manifest) JSON() ([]byte, error) {
	m.Canonicalise()
	m.Normalise()
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, clock.Wrap(clock.CodeManifest, err)
	}
	return append(body, '\n'), nil
}

// Normalise replaces nil slices with empty ones so in-memory and persisted
// forms share identical semantics (nil vs empty must not perturb reports).
func (m *Manifest) Normalise() {
	if m.Inputs == nil {
		m.Inputs = []InputRecord{}
	}
	if m.Cues == nil {
		m.Cues = []CueRecord{}
	}
	if m.Programs == nil {
		m.Programs = []ProgramRecord{}
	}
	if m.Errors == nil {
		m.Errors = []ErrorRecord{}
	}
	for i := range m.Programs {
		p := &m.Programs[i]
		if p.Selections == nil {
			p.Selections = []SelectionRecord{}
		}
		if p.Conflicts == nil {
			p.Conflicts = []ConflictRecord{}
		}
		if p.Missing == nil {
			p.Missing = []MissingRecord{}
		}
		if p.Roles == nil {
			p.Roles = []string{}
		}
		if p.Coverage == nil {
			p.Coverage = []CoverageRecord{}
		}
	}
}

// Recount recomputes the aggregate counters from the program records.
func (m *Manifest) Recount() {
	m.MissingCount = 0
	m.ConflictCount = 0
	m.Unresolved = 0
	for _, p := range m.Programs {
		m.MissingCount += len(p.Missing)
		m.ConflictCount += len(p.Conflicts)
		for _, c := range p.Conflicts {
			if !c.Resolved {
				m.Unresolved++
			}
		}
	}
}

// Summary is the terminal-facing one-screen overview.
type Summary struct {
	RunID           string `json:"run_id"`
	ManifestDigest  string `json:"manifest_digest"`
	SameDigest      bool   `json:"same_digest_as_previous"`
	MissingCount    int    `json:"missing_count"`
	ConflictCount   int    `json:"conflict_count"`
	UnresolvedCount int    `json:"unresolved_conflict_count"`
	HalfBuilt       int    `json:"half_built_count"`
	ExitCode        int    `json:"exit_code"`
	CacheHits       int    `json:"cache_hits"`
	CacheMisses     int    `json:"cache_misses"`
	CacheHit        bool   `json:"cache_hit"`
	IndexRebuilt    bool   `json:"index_rebuilt"`
	ContentReused   bool   `json:"content_cache_reused"`
}

// NormaliseRole maps free-form role labels to canonical ones.
func NormaliseRole(s string) string {
	switch s {
	case "video", "audio", "subtitle":
		return s
	}
	return "asset"
}

// FormatMs renders nanoseconds as milliseconds with three decimals.
func FormatMs(ns int64) string {
	return fmt.Sprintf("%.3f", float64(ns)/1e6)
}
