// Package store persists pipeline stage transitions and checkpoint recovery
// positions as JSON files so an interrupted run can resume deterministically.
package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"mediasync/model"
)

// Stage is the pipeline lifecycle state.
type Stage string

const (
	StageNew       Stage = "NEW"
	StageIndexed   Stage = "INDEXED"
	StageRunning   Stage = "RUNNING"
	StagePaused    Stage = "PAUSED"
	StageReplaying Stage = "REPLAYING"
	StageCommitted Stage = "COMMITTED"
)

// allowedTransitions defines the legal stage graph.
var allowedTransitions = map[Stage][]Stage{
	StageNew:       {StageIndexed},
	StageIndexed:   {StageRunning},
	StageRunning:   {StagePaused, StageReplaying, StageCommitted},
	StagePaused:    {StageRunning, StageReplaying},
	StageReplaying: {StageRunning, StagePaused},
	StageCommitted: {},
}

// Checkpoint is one persisted recovery position at a segment boundary.
type Checkpoint struct {
	SegmentIndex int   `json:"segment_index"`
	EventIndex   int   `json:"event_index"`
	UnifiedNS    int64 `json:"unified_ns"`
}

// State is the full persisted job state.
type State struct {
	JobID       string       `json:"job_id"`
	Stage       Stage        `json:"stage"`
	Checkpoints []Checkpoint `json:"checkpoints"`
	// Failure records the last failure's recovery position without losing it.
	Failure *FailureRecord `json:"failure,omitempty"`
	// History is the ordered stage-transition audit trail.
	History []Transition `json:"history"`
}

// FailureRecord preserves a failure category and its recovery location.
type FailureRecord struct {
	Category     string `json:"category"`
	Source       string `json:"source"`
	Offset       int64  `json:"offset"`
	Sample       int64  `json:"sample"`
	SegmentIndex int    `json:"segment_index"`
	EventIndex   int    `json:"event_index"`
	Message      string `json:"message"`
}

// Transition is one entry in the stage audit trail.
type Transition struct {
	From Stage  `json:"from"`
	To   Stage  `json:"to"`
	Note string `json:"note,omitempty"`
}

// Store owns one job state file on disk.
type Store struct {
	root string
}

// New creates a Store rooted at dir (created if needed).
func New(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, model.NewError(model.CatCheckpoint, dir, err.Error())
	}
	return &Store{root: dir}, nil
}

func (s *Store) path(jobID string) string {
	return filepath.Join(s.root, jobID+".json")
}

// Init creates a fresh job in NEW, failing if one already exists.
func (s *Store) Init(jobID string) (*State, error) {
	p := s.path(jobID)
	if _, err := os.Stat(p); err == nil {
		return nil, model.NewError(model.CatCheckpoint, p, "job already exists")
	}
	st := &State{JobID: jobID, Stage: StageNew, History: []Transition{{From: "", To: StageNew}}}
	return st, s.Save(st)
}

// LoadOrInit returns the existing job state (supporting interrupted reruns and
// deterministic resume) or creates a fresh NEW state when none exists yet.
func (s *Store) LoadOrInit(jobID string) (*State, error) {
	if st, err := s.Load(jobID); err == nil {
		return st, nil
	}
	return s.Init(jobID)
}

// ResetForRerun returns a fresh NEW state for an existing job, clearing stage
// history, checkpoints and failure position so the run recomputes from
// scratch. Cross-run content memory (the separate dedup record) is untouched.
func (s *Store) ResetForRerun(jobID string) (*State, error) {
	st := &State{JobID: jobID, Stage: StageNew, History: []Transition{{From: "", To: StageNew}}}
	return st, s.Save(st)
}

// Load reads a job state, returning a structured checkpoint error if absent.
func (s *Store) Load(jobID string) (*State, error) {
	raw, err := os.ReadFile(s.path(jobID))
	if err != nil {
		return nil, model.NewError(model.CatCheckpoint, s.path(jobID), "state not found: "+err.Error())
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, model.NewError(model.CatCheckpoint, s.path(jobID), "corrupt state: "+err.Error())
	}
	return &st, nil
}

// Save atomically writes job state via a temp file plus rename.
func (s *Store) Save(st *State) error {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return model.NewError(model.CatCheckpoint, s.root, err.Error())
	}
	final := s.path(st.JobID)
	tmp := final + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return model.NewError(model.CatCheckpoint, tmp, err.Error())
	}
	if err := os.Rename(tmp, final); err != nil {
		return model.NewError(model.CatCheckpoint, final, err.Error())
	}
	return nil
}

// Transition validates and applies a stage change, recording it in history.
func (s *Store) Transition(st *State, to Stage, note string) error {
	for _, legal := range allowedTransitions[st.Stage] {
		if legal == to {
			st.History = append(st.History, Transition{From: st.Stage, To: to, Note: note})
			st.Stage = to
			return s.Save(st)
		}
	}
	return model.NewError(model.CatCheckpoint, st.JobID,
		fmt.Sprintf("illegal stage transition %s -> %s", st.Stage, to))
}

// AddCheckpoint persists a segment-boundary recovery position. One checkpoint
// per segment is retained (the latest wins) and the list stays ordered by
// segment index, which is the order in which replay must walk backwards.
func (s *Store) AddCheckpoint(st *State, cp Checkpoint) error {
	replaced := false
	for i := range st.Checkpoints {
		if st.Checkpoints[i].SegmentIndex == cp.SegmentIndex {
			st.Checkpoints[i] = cp
			replaced = true
			break
		}
	}
	if !replaced {
		st.Checkpoints = append(st.Checkpoints, cp)
	}
	sort.Slice(st.Checkpoints, func(i, j int) bool {
		if st.Checkpoints[i].SegmentIndex != st.Checkpoints[j].SegmentIndex {
			return st.Checkpoints[i].SegmentIndex < st.Checkpoints[j].SegmentIndex
		}
		return st.Checkpoints[i].UnifiedNS < st.Checkpoints[j].UnifiedNS
	})
	return s.Save(st)
}

// RecordFailure stores a failure and its recovery location without advancing
// the stage past PAUSED, so the position survives interruption.
func (s *Store) RecordFailure(st *State, rec FailureRecord) error {
	st.Failure = &rec
	if st.Stage != StagePaused && st.Stage != StageReplaying {
		if err := s.Transition(st, StagePaused, "failure: "+rec.Category); err != nil {
			return err
		}
	}
	return s.Save(st)
}

// ClearFailure drops a recovered failure record.
func (s *Store) ClearFailure(st *State) error {
	st.Failure = nil
	return s.Save(st)
}
