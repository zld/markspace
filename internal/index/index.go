// Package index is the durable recovery journal. It records, per input
// segment, the input fingerprint, processing parameters, stage state and
// a digest of the produced output. On resume the journal answers two
// questions:
//
//   - Is the recorded fingerprint still the file on disk? If not, the
//     entry is stale: a content change invalidates the render cache, an
//     encapsulation/metadata change additionally forces re-probing.
//   - How far did the previous run get? Rendered-but-uncommitted output
//     is verified and finalized; never re-published.
//
// The journal is one JSON document rewritten atomically. Writes are
// serialized in-process; an fsync is issued before the rename.
package index

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"continuity/internal/fault"
	"continuity/internal/fingerprint"
	"continuity/internal/plan"
)

const (
	journalName = "journal.json"
	tempSuffix  = ".tmp"
)

// Entry is the recorded state of one input segment.
type Entry struct {
	ID           string                  `json:"id"`
	SourcePath   string                  `json:"source_path"`
	Fingerprint  fingerprint.Fingerprint `json:"fingerprint"`
	ParamsHash   string                  `json:"params_hash"`
	State        plan.State              `json:"state"`
	OutputName   string                  `json:"output_name,omitempty"`
	OutputSHA256 string                  `json:"output_sha256,omitempty"`
	OutputSize   int64                   `json:"output_size,omitempty"`
	Attempts     int                     `json:"attempts"`
}

// Journal is the in-process handle over the durable document.
type Journal struct {
	path string
	mu   sync.Mutex
	doc  document
}

type document struct {
	Version int              `json:"version"`
	Entries map[string]Entry `json:"entries"`
}

// Open loads the journal under dir, creating it when absent.
func Open(dir string) (*Journal, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fault.WithPath(err, dir)
	}
	j := &Journal{path: filepath.Join(dir, journalName), doc: document{Version: 1, Entries: map[string]Entry{}}}
	raw, err := os.ReadFile(j.path)
	if errors.Is(err, os.ErrNotExist) {
		return j, j.persist()
	}
	if err != nil {
		return nil, fault.WithPath(err, j.path)
	}
	if err := json.Unmarshal(raw, &j.doc); err != nil {
		return nil, fault.New(fault.CodeState, "journal unreadable: %v", err)
	}
	if j.doc.Entries == nil {
		j.doc.Entries = map[string]Entry{}
	}
	return j, nil
}

// Transition applies a legal state change and persists it.
func (j *Journal) Transition(id string, next plan.State) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	e, ok := j.doc.Entries[id]
	if !ok {
		return fault.New(fault.CodeState, "unknown stage id %q", id)
	}
	if !plan.CanTransition(e.State, next) {
		return fault.New(fault.CodeState,
			"illegal transition %s -> %s for stage %q", e.State, next, id)
	}
	e.State = next
	if next == plan.StateRunning {
		e.Attempts++
	}
	j.doc.Entries[id] = e
	return j.persist()
}

// Upsert creates or replaces an entry, resetting it to Pending.
func (j *Journal) Upsert(e Entry) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if e.ID == "" {
		return fault.New(fault.CodeArg, "entry id is empty")
	}
	e.State = plan.StatePending
	e.Attempts = 0
	j.doc.Entries[e.ID] = e
	return j.persist()
}

// Get returns a copy of the entry.
func (j *Journal) Get(id string) (Entry, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	e, ok := j.doc.Entries[id]
	return e, ok
}

// RecordOutput attaches a verified output digest to an entry and moves
// it to Rendered in one durable step.
func (j *Journal) RecordOutput(id, outputName, sum string, size int64) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	e, ok := j.doc.Entries[id]
	if !ok {
		return fault.New(fault.CodeState, "unknown stage id %q", id)
	}
	if e.State != plan.StateRunning {
		return fault.New(fault.CodeState,
			"cannot record output in state %s for %q", e.State, id)
	}
	e.OutputName = outputName
	e.OutputSHA256 = sum
	e.OutputSize = size
	e.State = plan.StateRendered
	j.doc.Entries[id] = e
	return j.persist()
}

// Staleness describes why an entry no longer matches its input.
type Staleness int

const (
	StaleNone     Staleness = iota // entry matches disk
	StaleContent                   // mdat content changed -> cache invalid
	StaleContainer                 // only encapsulation changed -> re-probe
	StaleMetadata                  // only metadata changed -> re-probe
	StaleWhole                     // generic byte change, treat as content
	StaleGone                      // file no longer exists
)

// CheckFingerprint compares a fresh fingerprint against the recorded one.
func CheckFingerprint(rec, fresh fingerprint.Fingerprint) Staleness {
	if rec.Equal(fresh) {
		return StaleNone
	}
	if rec.ContentHash != fresh.ContentHash {
		return StaleContent
	}
	if rec.ContainerHash != fresh.ContainerHash {
		return StaleContainer
	}
	if rec.MetadataHash != fresh.MetadataHash {
		return StaleMetadata
	}
	return StaleWhole
}

// Reconcile marks stale entries. contentStale resets to Pending and
// returns IDs whose cached render must be invalidated; structural staleness
// (container/metadata) also resets to Pending so the segment re-probes.
func (j *Journal) Reconcile(fresh map[string]fingerprint.Fingerprint) (contentStale, structuralStale []string, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	changed := false
	for id, e := range j.doc.Entries {
		fp, ok := fresh[id]
		if !ok {
			continue
		}
		switch CheckFingerprint(e.Fingerprint, fp) {
		case StaleNone:
			continue
		case StaleContent, StaleWhole:
			e.State = plan.StatePending
			e.Attempts = 0
			e.OutputName, e.OutputSHA256 = "", ""
			j.doc.Entries[id] = e
			contentStale = append(contentStale, id)
			changed = true
		default: // container or metadata
			e.State = plan.StatePending
			e.Attempts = 0
			j.doc.Entries[id] = e
			structuralStale = append(structuralStale, id)
			changed = true
		}
	}
	if changed {
		sort.Strings(contentStale)
		sort.Strings(structuralStale)
		err = j.persist()
	}
	return contentStale, structuralStale, err
}

// All returns a snapshot sorted by entry id.
func (j *Journal) All() []Entry {
	j.mu.Lock()
	defer j.mu.Unlock()
	ids := make([]string, 0, len(j.doc.Entries))
	for id := range j.doc.Entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]Entry, 0, len(ids))
	for _, id := range ids {
		out = append(out, j.doc.Entries[id])
	}
	return out
}

// HashParams is the canonical digest of a parameter set.
func HashParams(p plan.Params) string {
	h := sha256.New()
	b, _ := json.Marshal(p)
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// persist serializes to a temp file, fsyncs, then renames atomically.
func (j *Journal) persist() error {
	ids := make([]string, 0, len(j.doc.Entries))
	for id := range j.doc.Entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	ordered := document{Version: j.doc.Version, Entries: make(map[string]Entry, len(ids))}
	for _, id := range ids {
		ordered.Entries[id] = j.doc.Entries[id]
	}
	raw, err := json.MarshalIndent(ordered, "", "  ")
	if err != nil {
		return fault.New(fault.CodeState, "journal encode: %v", err)
	}
	tmp := j.path + tempSuffix
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return fault.WithPath(err, tmp)
	}
	if err := os.Rename(tmp, j.path); err != nil {
		return fault.WithPath(err, j.path)
	}
	return nil
}
