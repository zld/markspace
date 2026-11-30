package migrate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"media-check/internal/fault"
)

const v1Doc = `{
  "version": 1,
  "codec": "h264",
  "timescale": 90000,
  "segments": [
    {"index": 0, "offset": 0, "size": 100, "duration": 3000, "timestamp": 0,
     "sha256": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "packets": 1}
  ],
  "keyframes": []
}`

func writeSource(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "manifest.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunReachesTarget(t *testing.T) {
	src := writeSource(t, v1Doc)
	stageDir := filepath.Join(t.TempDir(), "stage")
	res, err := Run(Options{Source: src, StagingDir: stageDir, Target: 2})
	if err != nil {
		t.Fatal(err)
	}
	if res.Interrupted {
		t.Fatal("unexpected interrupt")
	}
	if res.Final.Version != 2 || res.Final.Profile != "main" || res.Final.Duration != 3000 {
		t.Fatalf("final=%+v", res.Final)
	}
	if len(res.Stages) != 1 || res.Stages[0].Name != "migrate-1" {
		t.Fatalf("stages=%+v", res.Stages)
	}
	// Live source untouched.
	onDisk, _ := os.ReadFile(src)
	if string(onDisk) != v1Doc {
		t.Fatal("source manifest was modified")
	}
	if _, err := os.Stat(filepath.Join(stageDir, "migrate-1.json")); err != nil {
		t.Fatal("stage file missing")
	}
}

func TestInterruptKeepsStagingAndSource(t *testing.T) {
	src := writeSource(t, v1Doc)
	stageDir := filepath.Join(t.TempDir(), "stage")
	res, err := Run(Options{Source: src, StagingDir: stageDir, Target: 2, InterruptAfter: "migrate-1"})
	if err == nil {
		t.Fatal("expected interruption")
	}
	if !fault.IsInterrupted(err) {
		t.Fatalf("err=%v", err)
	}
	if !res.Interrupted {
		t.Fatal("result does not record interruption")
	}
	onDisk, _ := os.ReadFile(src)
	if string(onDisk) != v1Doc {
		t.Fatal("source manifest was modified by interrupted run")
	}
	names, err := StagedStages(stageDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "migrate-1.json" {
		t.Fatalf("staged=%v", names)
	}
}

func TestApplyFailureLeavesSource(t *testing.T) {
	bad := `{"version":1,"codec":"vp9","timescale":90000,"segments":[],"keyframes":[]}`
	src := writeSource(t, bad)
	stageDir := filepath.Join(t.TempDir(), "stage")
	_, err := Run(Options{Source: src, StagingDir: stageDir, Target: 2})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeMigrationStage {
		t.Fatalf("err=%v", err)
	}
	onDisk, _ := os.ReadFile(src)
	if string(onDisk) != bad {
		t.Fatal("source changed on failure")
	}
	names, _ := StagedStages(stageDir)
	if len(names) != 0 {
		t.Fatalf("failed stage was staged: %v", names)
	}
}

func TestVerifyFailureIsCaught(t *testing.T) {
	stages := Steps()
	broken := stages[0]
	broken.Verify = func(map[string]json.RawMessage) error {
		return fault.New(fault.CodeMigrationStage, 0, "deliberate")
	}
	doc := map[string]json.RawMessage{}
	_ = json.Unmarshal([]byte(v1Doc), &doc)
	if _, err := broken.Apply(cloneDoc(doc)); err != nil {
		t.Fatal(err)
	}
	next, err := broken.Apply(cloneDoc(doc))
	if err != nil {
		t.Fatal(err)
	}
	if err := broken.Verify(next); err == nil {
		t.Fatal("verify should fail")
	}
}

func TestAlreadyCurrent(t *testing.T) {
	src := writeSource(t, `{"version":2,"codec":"h264","timescale":90000,"segments":[],"keyframes":[]}`)
	stageDir := filepath.Join(t.TempDir(), "stage")
	res, err := Run(Options{Source: src, StagingDir: stageDir, Target: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Stages) != 0 || res.Final.Version != 2 {
		t.Fatalf("res=%+v", res)
	}
}

func TestDowngradeRejected(t *testing.T) {
	src := writeSource(t, `{"version":2,"codec":"h264","timescale":90000,"segments":[],"keyframes":[]}`)
	_, err := Run(Options{Source: src, StagingDir: filepath.Join(t.TempDir(), "s"), Target: 1})
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeMigrationVersion {
		t.Fatalf("err=%v", err)
	}
}

func TestBuildPlanMissingStep(t *testing.T) {
	doc := map[string]json.RawMessage{"version": json.RawMessage("3")}
	_, err := BuildPlan(doc, 5, Steps())
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeMigrationVersion {
		t.Fatalf("err=%v", err)
	}
}

func TestDiscard(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "stage")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Discard(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("staging dir still present")
	}
}
