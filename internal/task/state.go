// Package task drives the scan/index/merge/metrics pipeline as a durable
// state machine persisted in the same embedded SQLite database as the
// content index. Every legal transition first writes its stage result and
// checkpoint atomically and only then advances the task state, so an
// interrupted process resumes deterministically without appending output
// twice.
package task

import (
	"database/sql"
	"strings"
	"fmt"

	_ "modernc.org/sqlite"

	"mediad/internal/errorsx"
)

// State is the persisted task lifecycle state.
type State string

const (
	StateQueued       State = "queued"
	StateRunning      State = "running"
	StateCheckpointed State = "checkpointed"
	StateFailed       State = "failed"
	StateComplete     State = "complete"
)

// Stage names in pipeline order.
const (
	StageParse    = "parse"
	StageIndex    = "index"
	StageMerge    = "merge"
	StageMetrics  = "metrics"
)

// StagesInOrder is the deterministic pipeline ordering.
var StagesInOrder = []string{StageParse, StageIndex, StageMerge, StageMetrics}

// transitions defines the legal state machine edges.
var transitions = map[State][]State{
	StateQueued:       {StateRunning, StateFailed},
	StateRunning:      {StateCheckpointed, StateFailed, StateComplete},
	StateCheckpointed: {StateRunning, StateFailed, StateComplete},
	StateFailed:       {StateQueued, StateRunning},
	StateComplete:     {},
}

// RunRecord is one persisted task row.
type RunRecord struct {
	TaskKey         string
	State           State
	Stage           string
	InputSHA        string
	ParamsCanonical string
	ManifestSHA     string
	Reused          int
	Recomputed      int
	LastError       string
}

// StateStore persists task state in SQLite (the same DSN as the index).
type StateStore struct {
	db *sql.DB
}

// OpenState opens the task database and ensures the schema exists.
func OpenState(dsn string) (*StateStore, error) {
	db, err := sql.Open("sqlite", dsn+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, errorsx.Wrap(errorsx.CatStorage, dsn, -1, err)
	}
	s := &StateStore{db: db}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *StateStore) migrate() error {
	q := `CREATE TABLE IF NOT EXISTS task_runs (
		task_key TEXT PRIMARY KEY,
		state TEXT NOT NULL,
		stage TEXT NOT NULL DEFAULT '',
		input_sha TEXT NOT NULL,
		params_canonical TEXT NOT NULL,
		manifest_sha TEXT NOT NULL DEFAULT '',
		reused INTEGER NOT NULL DEFAULT 0,
		recomputed INTEGER NOT NULL DEFAULT 0,
		last_error TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
	)`
	if _, err := s.db.Exec(q); err != nil {
		return errorsx.Wrap(errorsx.CatStorage, "", -1, fmt.Errorf("task migrate: %w", err))
	}
	q2 := `CREATE TABLE IF NOT EXISTS stage_checkpoints (
		task_key TEXT NOT NULL,
		stage TEXT NOT NULL,
		stage_status TEXT NOT NULL,
		result_sha TEXT NOT NULL,
		reason TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
		PRIMARY KEY(task_key, stage)
	)`
	if _, err := s.db.Exec(q2); err != nil {
		return errorsx.Wrap(errorsx.CatStorage, "", -1, err)
	}
	// Idempotent column addition for databases created before result_json
	// existed; "duplicate column" means the migration already ran.
	if _, err := s.db.Exec(
		`ALTER TABLE stage_checkpoints ADD COLUMN result_json TEXT NOT NULL DEFAULT ''`); err != nil {
		if !strings.Contains(err.Error(), "duplicate column") {
			return errorsx.Wrap(errorsx.CatStorage, "", -1, err)
		}
	}
	return nil
}

// Close releases the handle.
func (s *StateStore) Close() error { return s.db.Close() }

// Enqueue inserts a fresh task row or returns the existing one unchanged,
// making repeated invocation idempotent.
func (s *StateStore) Enqueue(rec RunRecord) (RunRecord, bool, error) {
	if rec.State == "" {
		rec.State = StateQueued
	}
	res, err := s.db.Exec(
		`INSERT INTO task_runs(task_key, state, stage, input_sha, params_canonical)
		 VALUES(?,?,?,?,?)
		 ON CONFLICT(task_key) DO NOTHING`,
		rec.TaskKey, string(rec.State), rec.Stage, rec.InputSHA, rec.ParamsCanonical)
	if err != nil {
		return RunRecord{}, false, errorsx.Wrap(errorsx.CatStorage, rec.TaskKey, -1, err)
	}
	inserted, _ := res.RowsAffected()
	got, err := s.Get(rec.TaskKey)
	if err != nil {
		return RunRecord{}, false, err
	}
	return got, inserted == 1, nil
}

// Get loads a task row.
func (s *StateStore) Get(taskKey string) (RunRecord, error) {
	var rec RunRecord
	var state string
	err := s.db.QueryRow(
		`SELECT task_key, state, stage, input_sha, params_canonical,
		        manifest_sha, reused, recomputed, last_error
		 FROM task_runs WHERE task_key=?`, taskKey).Scan(
		&rec.TaskKey, &state, &rec.Stage, &rec.InputSHA, &rec.ParamsCanonical,
		&rec.ManifestSHA, &rec.Reused, &rec.Recomputed, &rec.LastError)
	if err == sql.ErrNoRows {
		return RunRecord{}, errorsx.New(errorsx.CatTask, taskKey, -1, "unknown task")
	}
	if err != nil {
		return RunRecord{}, errorsx.Wrap(errorsx.CatStorage, taskKey, -1, err)
	}
	rec.State = State(state)
	return rec, nil
}

// Transition validates and applies a state change. Illegal edges are
// rejected as CatTask errors so the machine can never skip states.
func (s *StateStore) Transition(taskKey string, from, to State) error {
	allowed, ok := transitions[from]
	if !ok {
		return errorsx.New(errorsx.CatTask, taskKey, -1, "unknown source state "+string(from))
	}
	legal := false
	for _, st := range allowed {
		if st == to {
			legal = true
			break
		}
	}
	if !legal {
		return errorsx.New(errorsx.CatTask, taskKey, -1,
			fmt.Sprintf("illegal transition %s -> %s", from, to))
	}
	res, err := s.db.Exec(
		`UPDATE task_runs SET state=?,
		 updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
		 WHERE task_key=? AND state=?`, string(to), taskKey, string(from))
	if err != nil {
		return errorsx.Wrap(errorsx.CatStorage, taskKey, -1, err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return errorsx.New(errorsx.CatTask, taskKey, -1,
			"transition lost: task state changed concurrently")
	}
	return nil
}

// ListUnfinished returns task keys not in a terminal state, used by
// startup recovery.
func (s *StateStore) ListUnfinished() ([]string, error) {
	rows, err := s.db.Query(
		`SELECT task_key FROM task_runs
		 WHERE state IN (?, ?, ?) ORDER BY task_key`,
		string(StateQueued), string(StateRunning), string(StateCheckpointed))
	if err != nil {
		return nil, errorsx.Wrap(errorsx.CatStorage, "", -1, err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, errorsx.Wrap(errorsx.CatStorage, "", -1, err)
		}
		keys = append(keys, k)
	}
	return keys, nil
}
