// Package migrate upgrades manifests one stage at a time inside a staging
// area.
//
// Each stage takes the output of the previous stage, validates it and only
// then advances. If a stage fails, the staging area keeps the last-good
// document and the live manifest is never touched, so the old manifest stays
// complete and usable.
package migrate

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"media-check/internal/fault"
	"media-check/internal/manifest"
)

// Step is one migration stage. Name is stable and used by --interrupt-after.
type Step struct {
	Name   string
	From   int
	To     int
	Apply  func(doc map[string]json.RawMessage) (map[string]json.RawMessage, error)
	Verify func(doc map[string]json.RawMessage) error
}

// StageRecord records an executed stage for reporting.
type StageRecord struct {
	Name string
	From int
	To   int
	OK   bool
}

// Plan is the ordered list of stages needed to reach the target version.
type Plan struct {
	Target int
	Steps  []Step
	From   int
}

// Steps returns the built-in migration ladder.
func Steps() []Step {
	return []Step{
		{
			Name: "migrate-1", From: 1, To: 2,
			Apply: func(doc map[string]json.RawMessage) (map[string]json.RawMessage, error) {
				if _, ok := doc["checks"]; !ok {
					doc["checks"] = mustJSON(map[string]string{"stage": "migrate-1"})
				}
				if _, ok := doc["profile"]; !ok {
					profile, err := codecProfile(doc)
					if err != nil {
						return nil, err
					}
					doc["profile"] = mustJSON(profile)
				}
				if _, ok := doc["duration"]; !ok {
					var total int64
					var segs []manifest.SegmentDoc
					if raw, ok := doc["segments"]; ok {
						if err := json.Unmarshal(raw, &segs); err != nil {
							return nil, fault.New(fault.CodeMigrationStage, 0, "segments: %v", err)
						}
					}
					for _, s := range segs {
						total += s.Duration
					}
					doc["duration"] = mustJSON(total)
				}
				doc["version"] = mustJSON(2)
				return doc, nil
			},
			Verify: func(doc map[string]json.RawMessage) error {
				var v int
				if err := json.Unmarshal(doc["version"], &v); err != nil || v != 2 {
					return fault.New(fault.CodeMigrationStage, 0, "stage did not produce version 2")
				}
				for _, key := range []string{"checks", "profile", "duration"} {
					if _, ok := doc[key]; !ok {
						return fault.New(fault.CodeMigrationStage, 0, "stage omitted %q", key)
					}
				}
				return nil
			},
		},
	}
}

func codecProfile(doc map[string]json.RawMessage) (string, error) {
	var codec string
	_ = json.Unmarshal(doc["codec"], &codec)
	switch codec {
	case "h264":
		return "main", nil
	case "h265":
		return "main10", nil
	case "av1":
		return "main", nil
	}
	return "", fault.New(fault.CodeMigrationStage, 0, "unsupported codec %q", codec)
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// BuildPlan chooses the stages to reach target from the document's version.
func BuildPlan(doc map[string]json.RawMessage, target int, stages []Step) (Plan, error) {
	var ver int
	if raw, ok := doc["version"]; ok {
		if err := json.Unmarshal(raw, &ver); err != nil {
			return Plan{}, fault.New(fault.CodeManifestVersion, 0, "version is not an integer")
		}
	} else {
		return Plan{}, fault.New(fault.CodeManifestVersion, 0, "manifest has no version")
	}
	if ver == target {
		return Plan{From: ver, Target: target}, nil
	}
	if ver > target {
		return Plan{}, fault.New(fault.CodeMigrationVersion, 0,
			"manifest version %d is newer than target %d", ver, target)
	}
	byFrom := map[int]Step{}
	for _, s := range stages {
		byFrom[s.From] = s
	}
	plan := Plan{From: ver, Target: target}
	for cur := ver; cur < target; {
		s, ok := byFrom[cur]
		if !ok {
			return Plan{}, fault.New(fault.CodeMigrationVersion, 0, "no migration from version %d", cur)
		}
		plan.Steps = append(plan.Steps, s)
		cur = s.To
	}
	return plan, nil
}

// Options controls a migration run.
type Options struct {
	// Source is the live manifest. It is never modified.
	Source string
	// StagingDir receives one file per executed stage.
	StagingDir string
	// Target is the destination version.
	Target int
	// InterruptAfter names a stage after which the run must stop as if the
	// process had been killed: the staging area keeps that stage's output
	// and the live manifest stays untouched.
	InterruptAfter string
}

// Result describes a completed or interrupted migration.
type Result struct {
	Stages      []StageRecord
	Final       *manifest.Manifest
	FinalBytes  []byte
	Interrupted bool
	StageFiles  []string
}

// Run executes the plan. It returns an interruption error when
// Options.InterruptAfter fires; the staging area is left with the last good
// stage so a later recovery can resume or discard it.
func Run(opts Options) (*Result, error) {
	if opts.Target == 0 {
		opts.Target = manifest.Version
	}
	if opts.StagingDir == "" {
		return nil, fault.New(fault.CodeMigrationStage, fault.OffsetUnknown, "no staging directory")
	}
	data, err := os.ReadFile(opts.Source)
	if err != nil {
		return nil, fault.Wrap(fault.CodeManifestUnreadable, fault.OffsetUnknown, err, "read %s", opts.Source)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fault.New(fault.CodeManifestUnreadable, 0, "source is not a JSON object")
	}
	plan, err := BuildPlan(doc, opts.Target, Steps())
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(opts.StagingDir, 0o755); err != nil {
		return nil, fault.Wrap(fault.CodeMigrationStage, fault.OffsetUnknown, err, "create staging")
	}
	res := &Result{}
	if len(plan.Steps) == 0 {
		// Already at target: still stage a validated copy.
		if err := writeStage(opts.StagingDir, "already-current", doc); err != nil {
			return nil, err
		}
		m, err := manifest.Decode(data)
		if err != nil {
			return nil, err
		}
		res.Final = m
		res.FinalBytes = data
		return res, nil
	}
	cur := doc
	for _, step := range plan.Steps {
		next, err := step.Apply(cloneDoc(cur))
		if err != nil {
			return nil, fault.Wrap(fault.CodeMigrationStage, fault.OffsetUnknown, err,
				"stage %s apply failed; live manifest untouched", step.Name)
		}
		if err := step.Verify(next); err != nil {
			return nil, fault.Wrap(fault.CodeMigrationStage, fault.OffsetUnknown, err,
				"stage %s verification failed; live manifest untouched", step.Name)
		}
		if err := writeStage(opts.StagingDir, step.Name, next); err != nil {
			return nil, err
		}
		cur = next
		res.Stages = append(res.Stages, StageRecord{Name: step.Name, From: step.From, To: step.To, OK: true})
		res.StageFiles = append(res.StageFiles, filepath.Join(opts.StagingDir, step.Name+".json"))
		if opts.InterruptAfter == step.Name {
			res.Interrupted = true
			return res, fault.Interrupted("migration after " + step.Name)
		}
	}
	enc, err := json.Marshal(cur)
	if err != nil {
		return nil, fault.Wrap(fault.CodeMigrationStage, fault.OffsetUnknown, err, "encode result")
	}
	m, err := manifest.Decode(enc)
	if err != nil {
		// A stage produced a document the current adapter rejects; this is a
		// migration bug, not an input bug, but it must still stop publication.
		return nil, fault.Wrap(fault.CodeMigrationStage, fault.OffsetUnknown, err,
			"staged manifest failed adapter validation")
	}
	res.Final = m
	res.FinalBytes = enc
	return res, nil
}

func cloneDoc(doc map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(doc))
	for k, v := range doc {
		out[k] = append(json.RawMessage(nil), v...)
	}
	return out
}

func writeStage(dir, name string, doc map[string]json.RawMessage) error {
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return fault.Wrap(fault.CodeMigrationStage, fault.OffsetUnknown, err, "encode stage %s", name)
	}
	b = append(b, '\n')
	path := filepath.Join(dir, name+".json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return fault.Wrap(fault.CodeMigrationStage, fault.OffsetUnknown, err, "write stage %s", name)
	}
	return nil
}

// StagedStages lists completed stage files in the staging area, ordered by
// stage name. Used by recovery to decide what is complete.
func StagedStages(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fault.Wrap(fault.CodeMigrationStage, fault.OffsetUnknown, err, "read staging")
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names, nil
}

// Discard removes a staging area.
func Discard(dir string) error {
	return os.RemoveAll(dir)
}

// String renders a result for terminal output.
func (r *Result) String() string {
	return fmt.Sprintf("stages=%d interrupted=%v", len(r.Stages), r.Interrupted)
}
