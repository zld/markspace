package archive

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
)

// SchemaVersion is bumped whenever the checkpoint or manifest contract changes.
const SchemaVersion = 1

// Params are the user-visible knobs that define a job. They are part of the
// job key, so resuming with different values is refused rather than silently
// producing a different manifest.
type Params struct {
	Seed          int64  `json:"seed"`
	Budget        int64  `json:"budget"`
	ClockRate     uint32 `json:"clock_rate"`
	WaitWindow    uint64 `json:"wait_window"`
	WindowWidthNs int64  `json:"window_width_ns"`
	MaxElement    int64  `json:"max_element_bytes"`
}

// Normalized fills every default the pipeline relies on. It is idempotent.
func (p Params) Normalized() Params {
	if p.ClockRate == 0 {
		p.ClockRate = 90000
	}
	if p.WaitWindow == 0 {
		p.WaitWindow = 8
	}
	if p.WindowWidthNs <= 0 {
		p.WindowWidthNs = 1_000_000_000
	}
	if p.MaxElement <= 0 {
		p.MaxElement = DefaultMaxElementSize
	}
	if p.Budget < 0 {
		p.Budget = 0
	}
	return p
}

// taskKey folds the scenario into the params so that two scenarios sharing a
// seed and budget still have distinct task keys.
type taskKey struct {
	Scenario string `json:"scenario"`
	Params   Params `json:"params"`
}

// Key is the task key: a stable identity for one (scenario, seed, budget,
// params) job. It is shared by the checkpoint and the manifest.
func (p Params) Key(scenario Scenario) string {
	b, _ := json.Marshal(taskKey{Scenario: string(scenario), Params: p.Normalized()})
	return HashHex(sha256Bytes(b))
}

func sha256Bytes(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}

// Stage names a pipeline phase. The checkpoint always records the stage that
// is about to run.
type Stage string

const (
	StageScan      Stage = "scan"
	StageValidate  Stage = "validate"
	StageRestore   Stage = "restore"
	StageSummarize Stage = "summarize"
	StageDone      Stage = "done"
)

var stageOrder = map[Stage]int{
	StageScan: 0, StageValidate: 1, StageRestore: 2, StageSummarize: 3, StageDone: 4,
}

// InputRef identifies one input part without embedding its bytes.
type InputRef struct {
	Part   string `json:"part"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

func refsFor(f Files) []InputRef {
	return []InputRef{
		{Part: "media", Bytes: int64(len(f.Media)), SHA256: HashHex(sha256Bytes(f.Media))},
		{Part: "rtp", Bytes: int64(len(f.RTP)), SHA256: HashHex(sha256Bytes(f.RTP))},
	}
}

// InputDigest combines both parts with length prefixes, so moving a byte
// between inputs changes the digest.
func InputDigest(f Files) string { return Digest(f.Media, f.RTP) }

// Checkpoint is written atomically before every stage and after every restored
// interval.
type Checkpoint struct {
	Version       int        `json:"version"`
	Schema        int        `json:"schema"`
	Job           string     `json:"job"`
	Key           string     `json:"key"`
	InputDigest   string     `json:"input_digest"`
	Inputs        []InputRef `json:"inputs"`
	Params        Params     `json:"params"`
	Stage         Stage      `json:"stage"`
	Completed     []Stage    `json:"completed"`
	Restored      []string   `json:"restored"`
	RestoredBytes int64      `json:"restored_bytes"`
	RestoredSHA   string     `json:"restored_sha256,omitempty"`
	ManifestSHA   string     `json:"manifest_sha256,omitempty"`
	Note          string     `json:"note,omitempty"`
}

var (
	ErrCheckpointMissing = errors.New("checkpoint missing")
)

// StateError is a checkpoint/storage failure with a stable code.
type StateError struct {
	Code   ErrorCode
	Detail string
}

func (e *StateError) Error() string { return fmt.Sprintf("%s: %s", e.Code, e.Detail) }

// ValidateCheckpoint refuses to resume when the checkpoint belongs to another
// job, was written against different input bytes, or used different params.
func ValidateCheckpoint(cp *Checkpoint, job string, p Params, f Files, scenario Scenario) error {
	if cp == nil {
		return &StateError{Code: CodeCheckpointMismatch, Detail: "checkpoint is nil"}
	}
	if cp.Schema != SchemaVersion || cp.Version != SchemaVersion {
		return &StateError{Code: CodeCheckpointMismatch, Detail: fmt.Sprintf("schema %d/%d, want %d", cp.Schema, cp.Version, SchemaVersion)}
	}
	if cp.Job != job {
		return &StateError{Code: CodeCheckpointMismatch, Detail: fmt.Sprintf("job %q, want %q", cp.Job, job)}
	}
	if cp.Key != p.Normalized().Key(scenario) {
		return &StateError{Code: CodeCheckpointMismatch, Detail: "task key changed: params differ from the checkpoint"}
	}
	if !reflect.DeepEqual(cp.Params, p.Normalized()) {
		return &StateError{Code: CodeCheckpointMismatch, Detail: "params differ from the checkpoint"}
	}
	want := refsFor(f)
	if len(cp.Inputs) != len(want) {
		return &StateError{Code: CodeInputChanged, Detail: "input part count changed"}
	}
	for i := range want {
		if cp.Inputs[i] != want[i] {
			return &StateError{Code: CodeInputChanged, Detail: fmt.Sprintf("input part %q changed (bytes or digest)", want[i].Part)}
		}
	}
	if cp.InputDigest != InputDigest(f) {
		return &StateError{Code: CodeInputChanged, Detail: "combined input digest changed"}
	}
	return nil
}

// ReadCheckpoint loads a checkpoint. A missing file is reported distinctly so
// the caller can start a fresh job.
func ReadCheckpoint(path string) (*Checkpoint, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrCheckpointMissing
		}
		return nil, err
	}
	var cp Checkpoint
	if err := json.Unmarshal(b, &cp); err != nil {
		return nil, &StateError{Code: CodeCheckpointMismatch, Detail: "checkpoint is not valid JSON: " + err.Error()}
	}
	return &cp, nil
}

// WriteCheckpointAtomic writes a temporary file in the same directory, syncs
// it, and renames it over the checkpoint. A crash leaves either the previous
// checkpoint or the new one, never a torn file.
func WriteCheckpointAtomic(path string, cp *Checkpoint) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp, err := os.CreateTemp(dir, ".checkpoint-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func completedHas(cp *Checkpoint, st Stage) bool {
	for _, s := range cp.Completed {
		if s == st {
			return true
		}
	}
	return false
}

// markCompleted records a stage exactly once, in pipeline order.
func markCompleted(cp *Checkpoint, st Stage) {
	if completedHas(cp, st) {
		return
	}
	cp.Completed = append(cp.Completed, st)
	sort.SliceStable(cp.Completed, func(i, j int) bool {
		return stageOrder[cp.Completed[i]] < stageOrder[cp.Completed[j]]
	})
}
