// Package recover replays a journal left behind by an interrupted run. Replay
// is idempotent: recorded stages with intact artifacts are reusable, orphaned
// artifacts are adopted only after re-hashing, and anything inconsistent stops
// the affected stage with a located reason instead of publishing again.
package recover

import (
	"errors"
	"fmt"
	"sort"

	"mediasync/internal/fault"
	"mediasync/internal/store"
)

// StageState is the recovery verdict for one stage.
type StageState string

const (
	// StateComplete means the stage is recorded and its artifact matches.
	StateComplete StageState = "complete"
	// StateOrphan means a valid artifact exists with no journal entry; it
	// will be adopted on replay.
	StateOrphan StageState = "orphan"
	// StateMissing means neither a journal entry nor a usable artifact
	// exists; the stage will be produced normally.
	StateMissing StageState = "missing"
	// StateBlocked means the stage's record or artifact is inconsistent and
	// it must not be republished until the cause is addressed.
	StateBlocked StageState = "blocked"
)

// StageReport is one stage's recovery outcome.
type StageReport struct {
	Stage  string     `json:"stage"`
	State  StageState `json:"state"`
	SHA256 string     `json:"sha256,omitempty"`
	Detail string     `json:"detail,omitempty"`
}

// Report is the full replay outcome.
type Report struct {
	Task      string        `json:"task"`
	Stages    []StageReport `json:"stages"`
	Faults    fault.Report  `json:"faults"`
	Reusable  int           `json:"reusable"`
	Adoptable int           `json:"adoptable"`
	Blocked   int           `json:"blocked"`
}

// Errors counts blocking faults.
func (r Report) Errors() int { return r.Faults.Errors() }

// Replay inspects store s and the candidate stage keys, without mutating
// anything except reading. The returned report tells the caller which stages
// are reusable, which orphans can be adopted, and which are blocked.
func Replay(s *store.Store, candidates []string) (Report, error) {
	rep := Report{Task: s.Task(), Faults: fault.Report{Stage: "recover"}}
	keys := append([]string(nil), candidates...)
	sort.Strings(keys)

	seen := map[string]bool{}
	for _, k := range keys {
		if k == "" || seen[k] {
			rep.Faults.Add(fault.Fault{Kind: fault.KindJournalCorrupt, Detail: fmt.Sprintf("duplicate or empty candidate %q", k)})
			continue
		}
		seen[k] = true
	}

	if err := s.Load(); err != nil {
		if errors.Is(err, store.ErrCorruptJournal) {
			rep.Faults.Add(fault.Fault{Kind: fault.KindJournalCorrupt, Detail: err.Error()})
			rep.Blocked = len(keys)
			for _, k := range keys {
				rep.Stages = append(rep.Stages, StageReport{Stage: k, State: StateBlocked, Detail: "journal corrupt"})
			}
			return rep, err
		}
		return rep, err
	}

	recorded := map[string]store.Entry{}
	for _, e := range s.Recorded() {
		recorded[e.Stage] = e
	}
	artifactState := s.ArtifactStates()

	for _, k := range keys {
		if e, ok := recorded[k]; ok {
			st := artifactState[k]
			if st.Exists && st.Matches {
				rep.Stages = append(rep.Stages, StageReport{Stage: k, State: StateComplete, SHA256: e.SHA256})
				rep.Reusable++
				continue
			}
			detail := "artifact missing"
			if st.Exists {
				detail = fmt.Sprintf("artifact hash %s != journal %s", st.SHA256, e.SHA256)
			}
			rep.Stages = append(rep.Stages, StageReport{Stage: k, State: StateBlocked, Detail: detail})
			rep.Faults.Add(fault.Fault{Kind: fault.KindArtifactMismatch, Detail: fmt.Sprintf("stage %q: %s", k, detail)})
			rep.Blocked++
			continue
		}
		if st, ok := artifactState[k]; ok && st.Exists {
			rep.Stages = append(rep.Stages, StageReport{Stage: k, State: StateOrphan, SHA256: st.SHA256,
				Detail: "artifact present without a journal entry; adopt after re-verifying"})
			rep.Adoptable++
			continue
		}
		rep.Stages = append(rep.Stages, StageReport{Stage: k, State: StateMissing})
	}
	return rep, nil
}

// ReuseCounts summarises replay for the run report.
type ReuseCounts struct {
	Reused      int `json:"reused"`
	Republished int `json:"republished"`
	Missing     int `json:"missing"`
}

// Counts derives the user-visible recovery counters from a replay report and
// the pipeline's post-run results. republished is the number of stages the
// pipeline produced fresh although the replay could have reused them.
func Counts(replay Report, publishedByStage map[string]bool) ReuseCounts {
	var c ReuseCounts
	for _, st := range replay.Stages {
		switch st.State {
		case StateComplete:
			c.Reused++
			if publishedByStage[st.Stage] {
				// Reusing a complete stage must never republish it.
				c.Republished++
			}
		case StateOrphan, StateMissing:
			c.Missing++
		}
	}
	return c
}
