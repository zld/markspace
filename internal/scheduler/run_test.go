package scheduler

import (
	"path/filepath"
	"testing"

	"relayctl/internal/checkpoint"
	"relayctl/internal/fault"
	"relayctl/internal/pack"
	"relayctl/internal/plan"
)

// deterministicExecutor hashes its identity into payload bytes.
type deterministicExecutor struct{ calls map[string]int }

func (e *deterministicExecutor) Execute(taskKey string, attempts int, inputDigest string) ([]byte, []pack.Segment, error) {
	if e.calls == nil {
		e.calls = map[string]int{}
	}
	e.calls[taskKey]++
	payload := []byte(taskKey + ":" + inputDigest + ":a" + itoa(attempts))
	segs := []pack.Segment{{Source: "src.mp4", StartByte: 0, EndByte: int64(len(payload))}}
	return payload, segs, nil
}

// flakyExecutor fails a configurable number of times per task before success.
type flakyExecutor struct {
	failuresLeft map[string]int
	inner        deterministicExecutor
}

func (f *flakyExecutor) Execute(taskKey string, attempts int, inputDigest string) ([]byte, []pack.Segment, error) {
	if f.failuresLeft[taskKey] > 0 {
		f.failuresLeft[taskKey]--
		return nil, nil, fault.New(fault.CodeTaskFailed, "transient failure")
	}
	return f.inner.Execute(taskKey, attempts, inputDigest)
}

func buildDAG(t *testing.T) *plan.DAG {
	t.Helper()
	d, err := plan.Build([]plan.Node{
		{Key: "scan", Kind: "scan"},
		{Key: "encode", Kind: "encode", DependsOn: []string{"scan"},
			Inputs: []string{"in1"}, Variants: []plan.Variant{{Name: "default", Quality: 5, Cost: 1, SizeBytes: 10}}},
		{Key: "pack", Kind: "pack", DependsOn: []string{"encode"},
			Inputs: []string{"in2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Solve(plan.Constraints{MinQuality: 1, Budget: 100}); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestRunHappyPathAndIdempotence(t *testing.T) {
	cp, _ := checkpoint.Load(filepath.Join(t.TempDir(), "cp.json"))
	exec := &deterministicExecutor{}
	results, err := Run(buildDAG(t), cp, exec, Config{MaxAttempts: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 3 {
		t.Fatalf("results = %d", len(results))
	}
	sums := map[string]string{}
	for _, r := range results {
		if r.Failed || r.Asset == nil {
			t.Fatalf("node %s should have succeeded", r.NodeKey)
		}
		sums[r.NodeKey] = r.Asset.SHA256
	}
	// Re-running with the same checkpoint must reuse everything and produce
	// no new executor calls.
	exec2 := &deterministicExecutor{}
	results2, err := Run(buildDAG(t), cp, exec2, Config{MaxAttempts: 2})
	if err != nil {
		t.Fatal(err)
	}
	reused := 0
	for _, r := range results2 {
		if !r.Reused {
			t.Fatalf("node %s should be reused on rerun", r.NodeKey)
		}
		reused++
	}
	if reused != 3 || len(exec2.calls) != 0 {
		t.Fatalf("rerun must be zero-compute: reused=%d calls=%v", reused, exec2.calls)
	}
}

func TestRetrySucceedsAndChecksumStable(t *testing.T) {
	cp, _ := checkpoint.Load(filepath.Join(t.TempDir(), "cp.json"))
	d := buildDAG(t)
	encKey := d.Nodes["encode"].Selected.Name
	_ = encKey
	// Fail the encode task twice, then succeed on attempt 3.
	taskKey := taskKeyOf(d.Nodes["encode"])
	flaky := &flakyExecutor{failuresLeft: map[string]int{taskKey: 2}}
	results, err := Run(d, cp, flaky, Config{MaxAttempts: 3})
	if err != nil {
		t.Fatal(err)
	}
	var enc Result
	for _, r := range results {
		if r.NodeKey == "encode" {
			enc = r
		}
	}
	if enc.Attempts != 3 {
		t.Fatalf("encode attempts = %d, want 3", enc.Attempts)
	}
	// A clean rerun using a fresh executor must land on the same checksum
	// because identical inputs, params and retry count are deterministic.
	cp2, _ := checkpoint.Load(filepath.Join(t.TempDir(), "cp2.json"))
	flaky2 := &flakyExecutor{failuresLeft: map[string]int{taskKey: 2}}
	results2, err := Run(buildDAG(t), cp2, flaky2, Config{MaxAttempts: 3})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results2 {
		if r.NodeKey == "encode" && r.Asset.SHA256 != enc.Asset.SHA256 {
			t.Fatal("retry count is part of identity; checksums must match")
		}
	}
}

func TestFailureNeverCompletesAndBlocksDependents(t *testing.T) {
	cp, _ := checkpoint.Load(filepath.Join(t.TempDir(), "cp.json"))
	alwaysFail := failingExecutor{}
	results, err := Run(buildDAG(t), cp, alwaysFail, Config{MaxAttempts: 2})
	if !fault.Is(err, fault.CodeTaskFailed) {
		t.Fatalf("want TASK_FAILED, got %v", err)
	}
	if cp.ReusableCount() != 0 {
		t.Fatal("no node may be checkpointed as complete after failure")
	}
	// The dependent pack node must report its first blocking dependency.
	for _, r := range results {
		if r.NodeKey == "pack" {
			if r.BlockedBy != "encode" || !r.Failed {
				t.Fatalf("pack must be blocked by encode, got %+v", r)
			}
			return
		}
	}
	t.Fatal("pack node missing from results")
}

func TestInjectedInterruptionResumes(t *testing.T) {
	dir := t.TempDir()
	cp, _ := checkpoint.Load(filepath.Join(dir, "cp.json"))
	d := buildDAG(t)
	// First run: scan completes, encode is interrupted on its first attempt
	// and exhausts retries.
	_, err := Run(d, cp, &deterministicExecutor{}, Config{
		MaxAttempts: 1, FailNext: map[string]bool{"encode": true},
	})
	if !fault.Is(err, fault.CodeTaskFailed) {
		t.Fatalf("want injected failure, got %v", err)
	}
	if !cp.Reusable("scan", taskKeyOf(d.Nodes["scan"]), inputDigestOf(d.Nodes["scan"])) {
		t.Fatal("scan checkpoint must survive the interruption")
	}
	// Resume without injection: scan is reused, the rest compute once.
	exec := &deterministicExecutor{}
	results, err := Run(d, cp, exec, Config{MaxAttempts: 2})
	if err != nil {
		t.Fatal(err)
	}
	reused := 0
	for _, r := range results {
		if r.Reused {
			reused++
		}
	}
	if reused < 1 {
		t.Fatalf("resume must reuse completed nodes, got %d", reused)
	}
}

type failingExecutor struct{}

func (failingExecutor) Execute(string, int, string) ([]byte, []pack.Segment, error) {
	return nil, nil, fault.New(fault.CodeTaskFailed, "boom")
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var b []byte
	for v > 0 {
		b = append([]byte{byte('0' + v%10)}, b...)
		v /= 10
	}
	return string(b)
}
