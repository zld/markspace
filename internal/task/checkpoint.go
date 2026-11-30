package task

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	"mediad/internal/errorsx"
	"mediad/internal/index"
)

// Checkpoint is the persisted record of one completed pipeline stage.
type Checkpoint struct {
	TaskKey     string
	Stage       string
	StageStatus string // "complete" or "reused"
	ResultSHA   string
	Reason      string // recompute reason, empty on first run/reuse
	ResultJSON  string // optional full stage output for deterministic reload
}

// CheckpointStore extends StateStore with stage checkpoints and atomic
// output writes.
type CheckpointStore struct {
	*StateStore
}

// NewCheckpointStore wraps an opened StateStore.
func NewCheckpointStore(ss *StateStore) *CheckpointStore {
	return &CheckpointStore{StateStore: ss}
}

// AtomicWriteFile writes data to path via a temp file + rename in the same
// directory, so a crash never leaves a partially written output behind.
func AtomicWriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return errorsx.Wrap(errorsx.CatStorage, path, -1, err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return errorsx.Wrap(errorsx.CatStorage, path, -1, err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return errorsx.Wrap(errorsx.CatStorage, path, -1, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return errorsx.Wrap(errorsx.CatStorage, path, -1, err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return errorsx.Wrap(errorsx.CatStorage, path, -1, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return errorsx.Wrap(errorsx.CatStorage, path, -1, err)
	}
	return nil
}

// SaveCheckpoint writes the stage result digest and checkpoint row, then
// advances the task into checkpointed state in one database transaction.
// The ordering (result/checkpoint first, state second) is the recovery
// contract: a checkpointed stage is never re-executed on resume.
func (c *CheckpointStore) SaveCheckpoint(cp Checkpoint) error {
	tx, err := c.db.Begin()
	if err != nil {
		return errorsx.Wrap(errorsx.CatStorage, cp.TaskKey, -1, err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(
		`INSERT INTO stage_checkpoints(task_key, stage, stage_status, result_sha, reason, result_json)
		 VALUES(?,?,?,?,?,?)
		 ON CONFLICT(task_key, stage) DO UPDATE SET
			stage_status=excluded.stage_status,
			result_sha=excluded.result_sha,
			reason=excluded.reason,
			result_json=excluded.result_json,
			updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')`,
		cp.TaskKey, cp.Stage, cp.StageStatus, cp.ResultSHA, cp.Reason, cp.ResultJSON); err != nil {
		return errorsx.Wrap(errorsx.CatStorage, cp.TaskKey, -1, err)
	}
	if _, err := tx.Exec(
		`UPDATE task_runs SET stage=?, state=?,
			updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
		 WHERE task_key=?`,
		cp.Stage, string(StateCheckpointed), cp.TaskKey); err != nil {
		return errorsx.Wrap(errorsx.CatStorage, cp.TaskKey, -1, err)
	}
	if err := tx.Commit(); err != nil {
		return errorsx.Wrap(errorsx.CatStorage, cp.TaskKey, -1, err)
	}
	return nil
}

// GetCheckpoint returns a stage checkpoint and ok=false when the stage has
// not completed yet.
func (c *CheckpointStore) GetCheckpoint(taskKey, stage string) (Checkpoint, bool, error) {
	var cp Checkpoint
	err := c.db.QueryRow(
		`SELECT task_key, stage, stage_status, result_sha, reason, result_json
		 FROM stage_checkpoints WHERE task_key=? AND stage=?`,
		taskKey, stage).Scan(&cp.TaskKey, &cp.Stage, &cp.StageStatus,
		&cp.ResultSHA, &cp.Reason, &cp.ResultJSON)
	if err == sql.ErrNoRows {
		return Checkpoint{}, false, nil
	}
	if err != nil {
		return Checkpoint{}, false, errorsx.Wrap(errorsx.CatStorage, taskKey, -1, err)
	}
	return cp, true, nil
}

// MarkRunning transitions a checkpointed/queued task back to running for
// the next stage.
func (c *CheckpointStore) MarkRunning(taskKey string) error {
	rec, err := c.Get(taskKey)
	if err != nil {
		return err
	}
	switch rec.State {
	case StateQueued:
		return c.Transition(taskKey, StateQueued, StateRunning)
	case StateCheckpointed:
		return c.Transition(taskKey, StateCheckpointed, StateRunning)
	case StateRunning:
		return nil
	default:
		return errorsx.New(errorsx.CatTask, taskKey, -1,
			fmt.Sprintf("cannot run from state %s", rec.State))
	}
}

// Fail records the structured failure reason and moves the task to failed.
func (c *CheckpointStore) Fail(taskKey string, cause error) error {
	if _, err := c.db.Exec(
		`UPDATE task_runs SET state=?, last_error=?,
			updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
		 WHERE task_key=?`,
		string(StateFailed), cause.Error(), taskKey); err != nil {
		return errorsx.Wrap(errorsx.CatStorage, taskKey, -1, err)
	}
	return nil
}

// Complete marks the task finished and stores final counters plus the
// merged manifest digest.
func (c *CheckpointStore) Complete(taskKey, manifestSHA string, reused, recomputed int) error {
	tx, err := c.db.Begin()
	if err != nil {
		return errorsx.Wrap(errorsx.CatStorage, taskKey, -1, err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(
		`UPDATE task_runs SET state=?, manifest_sha=?, reused=?, recomputed=?,
			updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
		 WHERE task_key=?`,
		string(StateComplete), manifestSHA, reused, recomputed, taskKey); err != nil {
		return errorsx.Wrap(errorsx.CatStorage, taskKey, -1, err)
	}
	return tx.Commit()
}

// ensure index import stays used for digest helpers in callers/tests.
var _ = index.SHA256String
