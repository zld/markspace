// Package checkpoint persists an incremental pipeline's progress as atomic,
// checksummed snapshots. Recovery resumes from the last complete stage and
// rolls back any partial work, so an interrupted run never leaves half-built
// artifacts behind.
package checkpoint

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"archivectl/internal/clock"
)

// Stage names the pipeline phases in execution order.
const (
	StageDiscover = "discover"
	StageIndex    = "index"
	StageSubtitle = "subtitle"
	StageMerge    = "merge"
	StageReport   = "report"
	StageVerify   = "verify"
)

// Stages is the canonical order.
var Stages = []string{StageDiscover, StageIndex, StageSubtitle, StageMerge, StageReport, StageVerify}

// StageOrdinal returns the 1-based ordinal of a stage, or 0 if unknown.
func StageOrdinal(stage string) int {
	for i, s := range Stages {
		if s == stage {
			return i + 1
		}
	}
	return 0
}

// StageState records the outcome of one pipeline stage for one input set.
type StageState struct {
	Stage         string            `json:"stage"`
	Status        string            `json:"status"` // pending, running, complete, failed
	InputFinger   string            `json:"input_fingerprint"`
	OutputDigest  string            `json:"output_digest"`
	Artifacts     []string          `json:"artifacts,omitempty"`
	CacheKeys     []string          `json:"cache_keys,omitempty"`
	Metadata      map[string]string `json:"metadata,omitempty"`
	StartedAtNs   int64             `json:"started_at_ns"`
	CompletedAtNs int64             `json:"completed_at_ns"`
	Error         string            `json:"error,omitempty"`
}

// State is a complete checkpoint.
type State struct {
	Version     int                   `json:"version"`
	RunID       string                `json:"run_id"`
	WorkDir     string                `json:"work_dir"`
	CreatedAtNs int64                 `json:"created_at_ns"`
	UpdatedAtNs int64                 `json:"updated_at_ns"`
	Stages      map[string]StageState `json:"stages"`
	Staging     []string              `json:"staging,omitempty"` // partial artifacts to delete on rollback
	Manifest    string                `json:"manifest_digest"`
	HalfBuilt   int                   `json:"half_built_count"`
	Rollbacks   []Rollback            `json:"rollbacks,omitempty"`
	// Prev captures the state before the most recent completed run so a
	// rollback can restore it and report before/after digests.
	Prev *Snapshot `json:"prev,omitempty"`
}

// Snapshot is a minimal restorable image of a prior run.
type Snapshot struct {
	RunID       string                `json:"run_id"`
	Manifest    string                `json:"manifest_digest"`
	Stages      map[string]StageState `json:"stages"`
	CreatedAtNs int64                 `json:"created_at_ns"`
}

// Rollback records one rollback action.
type Rollback struct {
	AtNs         int64  `json:"at_ns"`
	FromManifest string `json:"from_manifest"`
	ToManifest   string `json:"to_manifest"`
	ToRunID      string `json:"to_run_id"`
	Reason       string `json:"reason"`
	Success      bool   `json:"success"`
	Failure      string `json:"failure,omitempty"`
}

// Store manages checkpoint files under a directory.
type Store struct {
	dir string
	now func() int64
	// FailAfter, when set, makes every Save fail after writing the staging
	// file but before the atomic rename. Used for fault injection.
	FailAfter bool
	// tearOnce makes exactly the next Save leave only a .tmp file (the
	// in-memory state is abandoned), simulating a crash mid-write.
	tearOnce bool
}

// TearNextSave arranges for the next Save to fail after writing the staging
// file but before the atomic rename, simulating a power loss during the
// checkpoint write. Later saves behave normally.
func (s *Store) TearNextSave() { s.tearOnce = true }

// TearOnDisk deletes the durable checkpoint and leaves a truncated .tmp in its
// place. This models a crash that lost the previous rename, so recovery must
// detect the stray file and rebuild rather than trust it.
func (s *Store) TearOnDisk(runID string) error {
	path := s.Path(runID)
	_ = os.Remove(path)
	return os.WriteFile(path+".tmp", []byte(`{"checksum":"deadbeef","body":{`), 0o644)
}

// Options configures the store.
type Options struct {
	Dir string
	Now func() int64
}

// Open prepares the checkpoint directory.
func Open(opts Options) (*Store, error) {
	if opts.Dir == "" {
		return nil, clock.New(clock.CodeInput, clock.ErrInput, "checkpoint dir required")
	}
	if opts.Now == nil {
		opts.Now = func() int64 { return time.Now().UnixNano() }
	}
	if err := os.MkdirAll(opts.Dir, 0o755); err != nil {
		return nil, clock.Wrap(clock.CodeInput, err)
	}
	return &Store{dir: opts.Dir, now: opts.Now}, nil
}

// Dir returns the store directory.
func (s *Store) Dir() string { return s.dir }

// Path returns the checkpoint file for a run ID.
func (s *Store) Path(runID string) string {
	return filepath.Join(s.dir, runID+".json")
}

// NewState allocates an empty checkpoint.
func NewState(runID, workDir string, now int64) *State {
	return &State{
		Version:     1,
		RunID:       runID,
		WorkDir:     workDir,
		CreatedAtNs: now,
		UpdatedAtNs: now,
		Stages:      map[string]StageState{},
	}
}

// Save writes st atomically. A checksum envelope guards against torn writes.
// The body is marshalled compactly and stored verbatim: encoding/json
// compacts RawMessage during encoding, so checksumming and storing the same
// compact bytes keeps the checksum valid across the round trip.
func (s *Store) Save(st *State) error {
	st.UpdatedAtNs = s.now()
	body, err := json.Marshal(st)
	if err != nil {
		return clock.Wrap(clock.CodeCheckpoint, err)
	}
	sum := sha256.Sum256(body)
	env := envelope{Checksum: hex.EncodeToString(sum[:]), Body: body}
	data, err := json.Marshal(env)
	if err != nil {
		return clock.Wrap(clock.CodeCheckpoint, err)
	}
	path := s.Path(st.RunID)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return clock.Wrap(clock.CodeCheckpoint, err)
	}
	if s.FailAfter || s.tearOnce {
		// Simulate power loss: the temp file exists but is never renamed.
		s.tearOnce = false
		return clock.New(clock.CodeInterrupted, clock.ErrInterrupted, "injected checkpoint interruption")
	}
	if err := os.Rename(tmp, path); err != nil {
		return clock.Wrap(clock.CodeCheckpoint, err)
	}
	return nil
}

// Load reads and verifies a checkpoint. A corrupt envelope or checksum is a
// stable E_CHECKPOINT_CORRUPT error.
func (s *Store) Load(runID string) (*State, error) {
	path := s.Path(runID)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, clock.New(clock.CodeCheckpointMiss, clock.ErrCheckpointMissing, "checkpoint not found: "+runID)
		}
		return nil, clock.Wrap(clock.CodeCheckpoint, err)
	}
	var env envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return nil, clock.At(clock.CodeCheckpoint, clock.ErrCheckpoint, 0, 0, "envelope unreadable: "+err.Error())
	}
	sum := sha256.Sum256(env.Body)
	if hex.EncodeToString(sum[:]) != env.Checksum {
		return nil, clock.New(clock.CodeCheckpoint, clock.ErrCheckpoint, "checksum mismatch")
	}
	var st State
	if err := json.Unmarshal(env.Body, &st); err != nil {
		return nil, clock.Wrap(clock.CodeCheckpoint, err)
	}
	if st.Stages == nil {
		st.Stages = map[string]StageState{}
	}
	return &st, nil
}

// CleanupStaging removes leftovers from an interrupted Save and returns the
// number of files deleted. It is safe to call repeatedly.
func (s *Store) CleanupStaging() (int, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return 0, clock.Wrap(clock.CodeCheckpoint, err)
	}
	n := 0
	for _, de := range entries {
		if strings.HasSuffix(de.Name(), ".tmp") {
			if err := os.Remove(filepath.Join(s.dir, de.Name())); err == nil {
				n++
			}
		}
	}
	return n, nil
}

// FindStaging reports whether an interrupted Save left a temp file.
func (s *Store) FindStaging() []string {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, de := range entries {
		if strings.HasSuffix(de.Name(), ".tmp") {
			out = append(out, filepath.Join(s.dir, de.Name()))
		}
	}
	sort.Strings(out)
	return out
}

// envelope wraps the checkpoint body with its checksum.
type envelope struct {
	Checksum string          `json:"checksum"`
	Body     json.RawMessage `json:"body"`
}

// BeginStage marks a stage as running and records its input fingerprint.
func (st *State) BeginStage(stage, inputFinger string, now int64) error {
	if StageOrdinal(stage) == 0 {
		return clock.New(clock.CodeCheckpoint, clock.ErrCheckpoint, "unknown stage "+stage)
	}
	prev, ok := st.Stages[stage]
	if ok && prev.InputFinger == inputFinger && prev.Status == "complete" {
		// Nothing to do; caller should detect this via NeedsStage.
		return nil
	}
	st.Stages[stage] = StageState{
		Stage:       stage,
		Status:      "running",
		InputFinger: inputFinger,
		StartedAtNs: now,
	}
	st.UpdatedAtNs = now
	return nil
}

// NeedsStage reports whether a stage must run given the current input
// fingerprint. A completed stage with the same fingerprint and a non-empty
// output digest can be skipped.
func (st *State) NeedsStage(stage, inputFinger string) bool {
	s, ok := st.Stages[stage]
	if !ok {
		return true
	}
	if s.Status != "complete" {
		return true
	}
	if s.InputFinger != inputFinger {
		return true
	}
	return s.OutputDigest == ""
}

// CompleteStage records a successful stage.
func (st *State) CompleteStage(stage, outputDigest string, artifacts, cacheKeys []string, meta map[string]string, now int64) {
	s := st.Stages[stage]
	s.Stage = stage
	s.Status = "complete"
	s.OutputDigest = outputDigest
	s.Artifacts = append([]string(nil), artifacts...)
	s.CacheKeys = append([]string(nil), cacheKeys...)
	s.Metadata = meta
	s.CompletedAtNs = now
	s.Error = ""
	st.Stages[stage] = s
	st.UpdatedAtNs = now
}

// FailStage records a failed stage.
func (st *State) FailStage(stage, errMsg string, now int64) {
	s := st.Stages[stage]
	s.Stage = stage
	s.Status = "failed"
	s.Error = errMsg
	s.CompletedAtNs = now
	st.Stages[stage] = s
	st.UpdatedAtNs = now
}

// LastComplete returns the latest completed stage in canonical order.
func (st *State) LastComplete() string {
	last := ""
	for _, name := range Stages {
		if s, ok := st.Stages[name]; ok && s.Status == "complete" {
			last = name
		}
	}
	return last
}

// FirstIncomplete returns the first stage that is not complete.
func (st *State) FirstIncomplete() string {
	for _, name := range Stages {
		if s, ok := st.Stages[name]; ok && s.Status == "complete" {
			continue
		}
		return name
	}
	return ""
}

// InvalidateFrom drops this stage and every later stage so recovery re-runs
// them. Earlier complete stages are preserved.
func (st *State) InvalidateFrom(stage string) []string {
	ord := StageOrdinal(stage)
	if ord == 0 {
		return nil
	}
	var dropped []string
	for _, name := range Stages {
		if StageOrdinal(name) < ord {
			continue
		}
		if _, ok := st.Stages[name]; ok {
			delete(st.Stages, name)
			dropped = append(dropped, name)
		}
	}
	return dropped
}

// AffectedStages maps a set of invalidated cache namespaces to pipeline
// stages that must re-run. This is how an input fingerprint change cascades.
func AffectedStages(namespaces []string) []string {
	nsToStage := map[string]string{
		"content":         StageIndex,
		"container-index": StageIndex,
		"metadata-index":  StageIndex,
		"subtitle-parse":  StageSubtitle,
	}
	seen := map[string]bool{}
	var out []string
	for _, ns := range namespaces {
		if st, ok := nsToStage[ns]; ok && !seen[st] {
			seen[st] = true
			out = append(out, st)
		}
	}
	sort.Slice(out, func(i, j int) bool { return StageOrdinal(out[i]) < StageOrdinal(out[j]) })
	return out
}

// Recover computes the recovery plan for a state: which stages resume and
// which partial artifacts are removed. It never mutates the checkpoint.
type Recovery struct {
	ResumeFrom     string   `json:"resume_from"`
	LastComplete   string   `json:"last_complete"`
	Skipped        []string `json:"skipped"`
	Rerun          []string `json:"rerun"`
	StagingRemoved int      `json:"staging_removed"`
	PartialStages  []string `json:"partial_stages"`
	BeforeManifest string   `json:"before_manifest"`
	BeforeRunID    string   `json:"before_run_id"`
	// Resumed, StagesSkipped and StagingPurged are run-scoped facts filled in
	// by the caller.
	Resumed       bool `json:"resumed"`
	StagesSkipped int  `json:"stages_skipped"`
	StagingPurged int  `json:"staging_purged"`
}

// pipelineStages are the stages the pipeline itself executes. Verify is a
// post-hoc check, not a pipeline stage, so recovery never plans to run it.
var pipelineStages = []string{StageDiscover, StageIndex, StageSubtitle, StageMerge, StageReport}

// PlanRecovery inspects st and reports the resume point.
func PlanRecovery(st *State) Recovery {
	rec := Recovery{
		LastComplete:   st.LastComplete(),
		BeforeManifest: st.Manifest,
		BeforeRunID:    st.RunID,
	}
	for _, name := range pipelineStages {
		s, ok := st.Stages[name]
		if ok && s.Status == "complete" {
			rec.Skipped = append(rec.Skipped, name)
			continue
		}
		rec.Rerun = append(rec.Rerun, name)
		if ok && s.Status != "pending" && s.Status != "" {
			rec.PartialStages = append(rec.PartialStages, name)
		}
	}
	if len(rec.Rerun) > 0 {
		rec.ResumeFrom = rec.Rerun[0]
	}
	return rec
}

// StagingArtifacts returns the current list of staged (uncommitted) files.
func (st *State) StagingArtifacts() []string {
	return append([]string(nil), st.Staging...)
}

// SnapshotPrev freezes the current run as the rollback target.
func (st *State) SnapshotPrev() {
	st.Prev = &Snapshot{
		RunID:       st.RunID,
		Manifest:    st.Manifest,
		CreatedAtNs: st.CreatedAtNs,
		Stages:      map[string]StageState{},
	}
	for k, v := range st.Stages {
		st.Prev.Stages[k] = v
	}
}

// RollbackToPrev restores the checkpoint to its previous snapshot and writes
// a rollback record. The report compares before/after manifest digests.
func (s *Store) RollbackToPrev(st *State, reason string) (Rollback, error) {
	rb := Rollback{
		AtNs:         s.now(),
		FromManifest: st.Manifest,
		Reason:       reason,
	}
	if st.Prev == nil {
		rb.Success = false
		rb.Failure = "no previous snapshot"
		st.Rollbacks = append(st.Rollbacks, rb)
		// Persist the failure so the audit trail outlives this process.
		_ = s.Save(st)
		return rb, clock.New(clock.CodeRollback, clock.ErrRollback, rb.Failure)
	}
	prev := st.Prev
	rb.ToManifest = prev.Manifest
	rb.ToRunID = prev.RunID
	// Remove any staged artifacts from the interrupted run.
	for _, p := range st.Staging {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			rb.Success = false
			rb.Failure = "failed to remove staging artifact " + p + ": " + err.Error()
			st.Rollbacks = append(st.Rollbacks, rb)
			_ = s.Save(st)
			return rb, clock.New(clock.CodeRollback, clock.ErrRollback, rb.Failure)
		}
	}
	st.Stages = map[string]StageState{}
	for k, v := range prev.Stages {
		st.Stages[k] = v
	}
	st.Manifest = prev.Manifest
	st.Staging = nil
	rb.Success = true
	st.Rollbacks = append(st.Rollbacks, rb)
	st.Prev = nil
	if err := s.Save(st); err != nil {
		rb.Success = false
		rb.Failure = "rollback save failed: " + err.Error()
		return rb, err
	}
	return rb, nil
}

// Describe renders a checkpoint for terminal output.
func Describe(st *State) string {
	var b strings.Builder
	fmt.Fprintf(&b, "run=%s manifest=%s\n", st.RunID, short(st.Manifest))
	for _, name := range Stages {
		s, ok := st.Stages[name]
		if !ok {
			fmt.Fprintf(&b, "  %-9s pending\n", name)
			continue
		}
		fmt.Fprintf(&b, "  %-9s %-8s output=%s\n", name, s.Status, short(s.OutputDigest))
	}
	return b.String()
}

func short(h string) string {
	if len(h) <= 16 {
		return h
	}
	return h[:16]
}
