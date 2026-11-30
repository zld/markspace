package internal

import (
	"encoding/json"
	"sort"
)

// Manifest is the durable anomaly list for one packaging group. Every field
// needed to relocate a fault without re-reading input is present: input
// fingerprint, interval, representation, offset, error model version and the
// recovery state reached.
type Manifest struct {
	SchemaVersion    string                 `json:"error_model_version"`
	GroupFingerprint string                 `json:"group_fingerprint"`
	GeneratedAt      string                 `json:"generated_at"` // deterministic test clock, not wall time
	Entries          []ManifestEntry        `json:"entries"`
	Resume           map[string]ResumeState `json:"resume"`
}

// ResumeState is the per-representation recovery outcome embedded in the
// manifest so a rerun can prove which segments were reused versus redone.
type ResumeState struct {
	ResumeIndex    int    `json:"resume_index"`
	ReusedSegments int    `json:"reused_segments"`
	RedoneSegments []int  `json:"redone_segments"`
	ResumeTick     uint64 `json:"resume_tick"`
}

// ManifestEntry is one fully-qualified fault record.
type ManifestEntry struct {
	Code           ErrorCode `json:"code"`
	File           string    `json:"file"`
	Representation string    `json:"representation"`
	Offset         int64     `json:"offset"`
	Interval       Interval  `json:"interval"`
	Detail         string    `json:"detail"`
	InputFP        string    `json:"input_fingerprint"`
	RecoveryState  string    `json:"recovery_state"`
}

// BuildManifest assembles a manifest from scan faults, checksum faults and the
// recovery report, attaching each input's content fingerprint. The output is
// canonical: entries are sorted on the same keys as the scanner, so scanning
// the same input twice yields byte-identical manifests and hashes.
func BuildManifest(groupFP, stamp string, faults []*TraceError,
	fpByFile map[string]string, report *RecoverReport) *Manifest {

	entries := make([]ManifestEntry, 0, len(faults))
	for _, f := range faults {
		state := "unrecovered"
		if report != nil {
			state = recoveryStateFor(report, f)
		}
		entries = append(entries, ManifestEntry{
			Code: f.Code, File: f.File, Representation: f.Representation,
			Offset: f.Offset, Interval: f.Interval, Detail: f.Detail,
			InputFP:       fpByFile[f.File],
			RecoveryState: state,
		})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.Representation != b.Representation {
			return a.Representation < b.Representation
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Offset != b.Offset {
			return a.Offset < b.Offset
		}
		return a.Code < b.Code
	})
	m := &Manifest{
		SchemaVersion: ErrorModelVersion, GroupFingerprint: groupFP,
		GeneratedAt: stamp, Entries: entries,
		Resume: map[string]ResumeState{},
	}
	if report != nil {
		for rep, plan := range report.Plans {
			m.Resume[rep] = ResumeState{
				ResumeIndex:    plan.ResumeIndex,
				ReusedSegments: plan.ReusedSegments,
				RedoneSegments: append([]int(nil), plan.RedoneSegments...),
				ResumeTick:     plan.ResumeTick,
			}
		}
	}
	return m
}

// recoveryStateFor classifies a fault using the recovery report. Truncation
// and checksum faults stop materialization, so their segment is "blocked";
// sequence and tfdt faults do not block, and when their representation made
// progress they are recorded as "recovered".
func recoveryStateFor(report *RecoverReport, f *TraceError) string {
	switch f.Code {
	case ErrTruncatedBox, ErrChecksum:
		return "blocked"
	}
	if plan, ok := report.Plans[f.Representation]; ok && len(plan.RedoneSegments) > 0 {
		return "recovered"
	}
	return "blocked"
}

// Render emits canonical JSON and returns both the bytes and their SHA-256.
func (m *Manifest) Render() ([]byte, string, error) {
	raw, err := CanonicalJSON(m)
	if err != nil {
		return nil, "", err
	}
	return raw, ManifestHash(raw), nil
}

// MustRender panics only on marshal errors of library-owned structs.
func (m *Manifest) MustRender() ([]byte, string) {
	raw, hash, err := m.Render()
	if err != nil {
		panic(err)
	}
	return raw, hash
}

// DecodeManifest parses a manifest from canonical JSON (used by resume runs).
func DecodeManifest(raw []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return &m, nil
}
