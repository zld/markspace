package pipeline

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"mediarepair/internal/model"
	"mediarepair/internal/store"
)

// Context carries shared parameters and the previous stage's output to a
// stage function.
type Context struct {
	Root         string // input root directory
	ManifestPath string
	TaskDir      string
	Input        []byte // previous stage output (manifest bytes for parse)
}

// StageFunc executes one stage and returns its output bytes, which are
// checksummed and persisted as the stage artifact.
type StageFunc func(ctx *Context) ([]byte, error)

// Runner executes stages in fixed order with checkpoint recovery.
type Runner struct {
	Store        *store.Store
	RulesVersion string
	StageFuncs   map[model.Stage]StageFunc
}

// Result summarizes one run.
type Result struct {
	TaskID        string
	ResumedFrom   model.Stage   // last valid checkpoint reused, "" if fresh
	Ran           []model.Stage // stages executed in this run
	Reused        []model.Stage // stages skipped via valid checkpoints
	DigestDiffs   int           // re-executed stages whose output digest changed
	StoppedAfter  model.Stage   // set when stopped early by stopAfter
	FinalDigest   string
	CommittedPath string
}

const stateFile = "state.json"

// Run executes the pipeline for the given input. stopAfter, when non-empty,
// stops the run after that stage completes (simulating an interruption).
func (r *Runner) Run(inputDigest string, input []byte, ctx *Context, stopAfter model.Stage) (*Result, error) {
	taskID := store.TaskID(inputDigest, r.RulesVersion)
	taskDir, err := r.Store.TaskDir(taskID)
	if err != nil {
		return nil, err
	}
	ctx.TaskDir = taskDir
	res := &Result{TaskID: taskID}

	st := &State{TaskID: taskID, RulesVersion: r.RulesVersion}
	statePath := filepath.Join(taskDir, stateFile)
	if err := store.LoadJSON(statePath, st); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("corrupt checkpoint state: %w", err)
	}
	if st.TaskID != taskID || st.RulesVersion != r.RulesVersion {
		st = &State{TaskID: taskID, RulesVersion: r.RulesVersion}
	}

	cur := input
	curDigest := inputDigest
	fresh := true
	for _, stage := range model.Stages {
		fn := r.StageFuncs[stage]
		if fn == nil {
			return nil, fmt.Errorf("no function registered for stage %s", stage)
		}
		rec := st.Record(stage)
		if rec != nil && rec.InputDigest == curDigest {
			// Validate the checkpoint: artifact digest must match.
			data, err := os.ReadFile(filepath.Join(taskDir, rec.Artifact))
			if err == nil && store.Digest(data) == rec.OutputDigest {
				res.Reused = append(res.Reused, stage)
				cur, curDigest = data, rec.OutputDigest
				continue
			}
			// Validation failed: fall back and redo this stage.
		}
		if fresh && len(res.Reused) > 0 {
			res.ResumedFrom = res.Reused[len(res.Reused)-1]
		}
		fresh = false
		ctx.Input = cur
		out, err := fn(ctx)
		if err != nil {
			if perr := store.SaveJSON(statePath, st); perr != nil {
				return nil, perr
			}
			return res, err
		}
		outDigest := store.Digest(out)
		old := st.Record(stage)
		if old != nil && old.OutputDigest != "" && old.OutputDigest != outDigest {
			res.DigestDiffs++
		}
		artifact := filepath.Join("artifacts", string(stage)+".json")
		if err := store.WriteAtomic(filepath.Join(taskDir, artifact), out); err != nil {
			return res, err
		}
		if err := st.Advance(StageRecord{
			Stage: stage, InputDigest: curDigest,
			OutputDigest: outDigest, Artifact: artifact,
		}); err != nil {
			return res, err
		}
		if err := store.SaveJSON(statePath, st); err != nil {
			return res, err
		}
		res.Ran = append(res.Ran, stage)
		cur, curDigest = out, outDigest
		if stage == stopAfter {
			res.StoppedAfter = stage
			res.FinalDigest = curDigest
			return res, nil
		}
	}
	res.FinalDigest = curDigest
	return res, nil
}
