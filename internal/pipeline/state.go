// Package pipeline runs the fixed four-stage processing pipeline
// (parse, transform, validate, commit) with persistent checkpoints and
// crash recovery. Stages only ever advance in order.
package pipeline

import (
	"fmt"

	"mediarepair/internal/model"
)

// StageRecord is the checkpoint of one completed stage.
type StageRecord struct {
	Stage        model.Stage `json:"stage"`
	InputDigest  string      `json:"input_digest"`
	OutputDigest string      `json:"output_digest"`
	Artifact     string      `json:"artifact"` // path relative to task dir
}

// State is the persistent task state.
type State struct {
	TaskID       string        `json:"task_id"`
	RulesVersion string        `json:"rules_version"`
	Records      []StageRecord `json:"records"`
}

// Record returns the checkpoint for a stage, if present.
func (s *State) Record(st model.Stage) *StageRecord {
	for i := range s.Records {
		if s.Records[i].Stage == st {
			return &s.Records[i]
		}
	}
	return nil
}

// Advance appends or replaces the record for st, enforcing the fixed
// stage order: st must be the next stage after the last recorded one, or
// a re-execution of an already recorded stage (which truncates all later
// records).
func (s *State) Advance(rec StageRecord) error {
	idx := -1
	for i, st := range model.Stages {
		if st == rec.Stage {
			idx = i
			break
		}
	}
	if idx == -1 {
		return fmt.Errorf("unknown stage %q", rec.Stage)
	}
	// Determine the stage index of the last record.
	lastIdx := -1
	if len(s.Records) > 0 {
		for i, st := range model.Stages {
			if st == s.Records[len(s.Records)-1].Stage {
				lastIdx = i
			}
		}
	}
	switch {
	case idx == lastIdx+1:
		s.Records = append(s.Records, rec)
	case idx <= lastIdx:
		// Re-execution: truncate everything after idx-1 and append.
		s.Records = s.Records[:idx]
		s.Records = append(s.Records, rec)
	default:
		var last model.Stage
		if n := len(s.Records); n > 0 {
			last = s.Records[n-1].Stage
		}
		return fmt.Errorf("stage %s cannot follow %s: stages advance in order", rec.Stage, last)
	}
	return nil
}

// LastValid returns the stage of the last checkpoint, "" when none.
func (s *State) LastValid() model.Stage {
	if len(s.Records) == 0 {
		return ""
	}
	return s.Records[len(s.Records)-1].Stage
}
