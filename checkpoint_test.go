package archive

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func testFiles(seed int64) Files { return ScenarioFiles(seed, ScenarioFaults) }

func TestCheckpointAtomicWriteAndRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "checkpoint.json")
	if _, err := ReadCheckpoint(path); !errors.Is(err, ErrCheckpointMissing) {
		t.Fatalf("want missing, got %v", err)
	}
	cp := &Checkpoint{Version: SchemaVersion, Schema: SchemaVersion, Job: "j", Stage: StageScan}
	if err := WriteCheckpointAtomic(path, cp); err != nil {
		t.Fatal(err)
	}
	got, err := ReadCheckpoint(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Job != "j" || got.Stage != StageScan {
		t.Fatalf("round trip mismatch: %+v", got)
	}
	// No temp files may remain.
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("stray files: %v", entries)
	}
}

func TestValidateCheckpointRejects(t *testing.T) {
	f := testFiles(7)
	p := Params{Seed: 7, Budget: 4096}.Normalized()
	good := &Checkpoint{
		Version: SchemaVersion, Schema: SchemaVersion,
		Job: "job", Key: p.Key(ScenarioFaults), InputDigest: InputDigest(f),
		Inputs: refsFor(f), Params: p, Stage: StageScan,
	}
	if err := ValidateCheckpoint(good, "job", p, f, ScenarioFaults); err != nil {
		t.Fatalf("valid checkpoint rejected: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*Checkpoint)
		job    string
		params Params
		files  Files
		sc     Scenario
		code   ErrorCode
	}{
		{"job", func(c *Checkpoint) {}, "other", p, f, ScenarioFaults, CodeCheckpointMismatch},
		{"params", func(c *Checkpoint) {}, "job", Params{Seed: 7, Budget: 1}.Normalized(), f, ScenarioFaults, CodeCheckpointMismatch},
		{"scenario", func(c *Checkpoint) {}, "job", p, f, ScenarioNormal, CodeCheckpointMismatch},
		{"input", func(c *Checkpoint) {}, "job", p, Files{Media: []byte("x"), RTP: f.RTP}, ScenarioFaults, CodeInputChanged},
		{"schema", func(c *Checkpoint) { c.Schema = 99 }, "job", p, f, ScenarioFaults, CodeCheckpointMismatch},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cp := *good
			cp.Inputs = append([]InputRef(nil), good.Inputs...)
			tc.mutate(&cp)
			err := ValidateCheckpoint(&cp, tc.job, tc.params, tc.files, tc.sc)
			var se *StateError
			if !errors.As(err, &se) {
				t.Fatalf("want StateError, got %v", err)
			}
			if se.Code != tc.code {
				t.Fatalf("code=%s want %s", se.Code, tc.code)
			}
		})
	}
}

func TestJobResumeRefusesChangedParams(t *testing.T) {
	dir := t.TempDir()
	f := testFiles(7)
	p := Params{Budget: 4096}.Normalized()
	cfg := JobConfig{Dir: dir, Seed: 7, Budget: 4096, Scenario: ScenarioFaults, Params: p}
	job, err := NewJob(cfg, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := job.Run(f, ScanInputs(f, p)); err != nil {
		t.Fatal(err)
	}
	// Resume with a different budget must be refused, not silently produce a
	// second, different manifest.
	cfg2 := cfg
	cfg2.Budget = 2048
	cfg2.Params = Params{Budget: 2048}.Normalized()
	job2, err := NewJob(cfg2, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	f2 := testFiles(7)
	_, err = job2.Run(f2, ScanInputs(f2, cfg2.Params))
	var se *StateError
	if !errors.As(err, &se) {
		t.Fatalf("want StateError, got %v", err)
	}
}

func TestJobResumeRefusesChangedInput(t *testing.T) {
	dir := t.TempDir()
	f := testFiles(7)
	p := Params{Budget: 4096}.Normalized()
	cfg := JobConfig{Dir: dir, Seed: 7, Budget: 4096, Scenario: ScenarioFaults, Params: p}
	job, _ := NewJob(cfg, os.Stderr)
	if _, err := job.Run(f, ScanInputs(f, p)); err != nil {
		t.Fatal(err)
	}
	changed := Files{Media: Truncate(f.Media, len(f.Media)-100), RTP: f.RTP}
	job2, _ := NewJob(cfg, os.Stderr)
	_, err := job2.Run(changed, ScanInputs(changed, p))
	var se *StateError
	if !errors.As(err, &se) || se.Code != CodeInputChanged {
		t.Fatalf("want input-changed StateError, got %v", err)
	}
}

func TestJobStagesAdvance(t *testing.T) {
	dir := t.TempDir()
	f := ScenarioFiles(7, ScenarioNormal)
	p := Params{Budget: 1 << 20}.Normalized()
	cfg := JobConfig{Dir: dir, Seed: 7, Budget: 1 << 20, Scenario: ScenarioNormal, Params: p}
	job, _ := NewJob(cfg, os.Stderr)
	res, err := job.Run(f, ScanInputs(f, p))
	if err != nil {
		t.Fatal(err)
	}
	if res.Code != ExitOK {
		t.Fatalf("code=%d", res.Code)
	}
	cp, err := ReadCheckpoint(filepath.Join(job.Dir(), "checkpoint.json"))
	if err != nil {
		t.Fatal(err)
	}
	if cp.Stage != StageDone {
		t.Fatalf("stage=%s", cp.Stage)
	}
	want := []Stage{StageScan, StageValidate, StageRestore, StageSummarize}
	for i, st := range want {
		if cp.Completed[i] != st {
			t.Fatalf("completed=%v", cp.Completed)
		}
	}
}
