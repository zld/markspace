package dag

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"mediakernel/internal/fault"
)

func digest(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func node(name string, interval Interval, deps []string,
	fn func(*RunContext) (NodeResult, error)) *Node {
	return &Node{Name: name, Deps: deps, Input: interval, Config: "v1", Fn: fn}
}

func okNode(name string, body string, deps ...string) *Node {
	return node(name, Interval{0, int64(len(body))}, deps,
		func(rc *RunContext) (NodeResult, error) {
			out := []byte(body)
			for _, d := range rc.Node.Deps {
				out = append(out, rc.Deps[d].Outputs["data"]...)
			}
			return NodeResult{Summary: digest(out), Outputs: map[string][]byte{"data": out}}, nil
		})
}

func TestRunAndPersist(t *testing.T) {
	s, err := NewScheduler(filepath.Join(t.TempDir(), "dag"), 2)
	if err != nil {
		t.Fatal(err)
	}
	nodes := []*Node{
		okNode("a", "A"),
		okNode("b", "B", "a"),
		okNode("c", "C", "a"),
		okNode("d", "D", "b", "c"),
	}
	results, err := s.Run(nodes, NoRetry())
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 4 || s.ReusedCount() != 0 {
		t.Fatalf("results=%d reused=%d", len(results), s.ReusedCount())
	}
	out, err := s.Output("d", "data")
	if err != nil {
		t.Fatal(err)
	}
	// Each node emits its own body then its dependency outputs:
	// a="A", b="B"+"A"="BA", c="C"+"A"="CA", d="D"+"BA"+"CA"="DBACA".
	if string(out) != "DBACA" {
		t.Fatalf("pipeline output = %q", out)
	}
}

func TestReuseOnRerun(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dag")
	var calls int32
	mk := func() []*Node {
		calls = 0
		inc := func(rc *RunContext) (NodeResult, error) {
			atomic.AddInt32(&calls, 1)
			return NodeResult{Summary: "x", Outputs: map[string][]byte{"data": []byte("x")}}, nil
		}
		return []*Node{node("a", Interval{0, 1}, nil, inc)}
	}
	s, _ := NewScheduler(dir, 1)
	if _, err := s.Run(mk(), NoRetry()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("first run calls = %d", calls)
	}
	s2, _ := NewScheduler(dir, 1)
	if _, err := s2.Run(mk(), NoRetry()); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Fatalf("rerun should be fully cached, calls = %d", calls)
	}
	if s2.ReusedCount() != 1 {
		t.Fatalf("reused = %d", s2.ReusedCount())
	}
}

func TestInputChangeRerunsOnlyAffected(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dag")
	build := func(end int64) []*Node {
		// Output depends on the input interval, so changing the input changes
		// the summary and forces this node plus its dependents to rerun.
		base := node("base", Interval{0, end}, nil, func(rc *RunContext) (NodeResult, error) {
			out := []byte("base-" + string(rune('0'+rc.Node.Input.End)))
			return NodeResult{Summary: digest(out), Outputs: map[string][]byte{"data": out}}, nil
		})
		return []*Node{
			base,
			okNode("down", "Z", "base"),
			okNode("sibling", "S"),
		}
	}
	s, _ := NewScheduler(dir, 1)
	if _, err := s.Run(build(10), NoRetry()); err != nil {
		t.Fatal(err)
	}
	// Change only base's interval: base + its dependent "down" rerun, sibling reused.
	s2, _ := NewScheduler(dir, 1)
	if _, err := s2.Run(build(11), NoRetry()); err != nil {
		t.Fatal(err)
	}
	if s2.ReusedCount() != 1 {
		t.Fatalf("exactly one node should be reused, got %d", s2.ReusedCount())
	}
}

func TestFailureReportsBlockingDependency(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dag")
	boom := node("boom", Interval{0, 1}, nil, func(rc *RunContext) (NodeResult, error) {
		return NodeResult{}, fault.New(fault.CodeChecksumMismatch, "bad bytes").AtOffset(77)
	})
	down := okNode("down", "Z", "boom")
	s, _ := NewScheduler(dir, 1)
	_, err := s.Run([]*Node{boom, down}, NoRetry())
	fe := fault.AsError(err)
	if fe == nil || fe.Code != fault.CodeNodeFailed || fe.Node != "boom" {
		t.Fatalf("want node failure on boom, got %v", err)
	}
	// Reopen: boom's failure is persisted, a new run reports down as blocked
	// while carrying the root code and the exact byte offset.
	s2, _ := NewScheduler(dir, 1)
	s2.nodeByName = map[string]*Node{"boom": boom, "down": down}
	bf := s2.blockingFault([]string{"boom", "down"}, map[string]bool{"down": true})
	bfe := fault.AsError(bf)
	if bfe == nil || bfe.Code != fault.CodeBlockedDependency || bfe.Node != "down" {
		t.Fatalf("want blocked dependency on down, got %v", bf)
	}
	if bfe.Offset != 77 || bfe.TrackID != 0 {
		t.Fatalf("root error location lost: offset=%d", bfe.Offset)
	}
	// The persisted record itself keeps the root code for diagnostics.
	if rec := s2.records["boom"]; rec == nil || rec.Fault.Code != fault.CodeChecksumMismatch {
		t.Fatalf("persisted root fault missing: %+v", rec)
	}
}

func TestRetrySucceedsAndNoDuplicateOutput(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dag")
	var attempts int32
	var appends int32
	n := node("flaky", Interval{0, 1}, nil, func(rc *RunContext) (NodeResult, error) {
		atomic.AddInt32(&attempts, 1)
		if rc.Attempt < 3 {
			return NodeResult{}, fault.New(fault.CodeChecksumMismatch, "transient")
		}
		atomic.AddInt32(&appends, 1)
		return NodeResult{Summary: "ok", Outputs: map[string][]byte{"data": []byte("OK")}}, nil
	})
	policy := NewRetryPolicy(3, time.Millisecond, nil, func(time.Duration) {})
	s, _ := NewScheduler(dir, 1)
	if _, err := s.Run([]*Node{n}, policy); err != nil {
		t.Fatal(err)
	}
	if attempts != 3 || appends != 1 {
		t.Fatalf("attempts=%d appends=%d", attempts, appends)
	}
	out, _ := s.Output("flaky", "data")
	if string(out) != "OK" {
		t.Fatalf("output = %q", out)
	}
}

func TestNonRetryableErrorStopsImmediately(t *testing.T) {
	var attempts int32
	n := node("hard", Interval{0, 1}, nil, func(rc *RunContext) (NodeResult, error) {
		atomic.AddInt32(&attempts, 1)
		return NodeResult{}, fault.New(fault.CodeCorruptBox, "permanent")
	})
	policy := NewRetryPolicy(5, 0, func(err error) bool {
		return fault.AsError(err).Code == fault.CodeChecksumMismatch
	}, nil)
	s, _ := NewScheduler(filepath.Join(t.TempDir(), "dag"), 1)
	_, err := s.Run([]*Node{n}, policy)
	if fault.AsError(err).Code != fault.CodeNodeFailed || attempts != 1 {
		t.Fatalf("attempts=%d err=%v", attempts, err)
	}
}

func TestCycleAndUnknownDepRejected(t *testing.T) {
	a := okNode("a", "A", "b")
	b := okNode("b", "B", "a")
	s, _ := NewScheduler(filepath.Join(t.TempDir(), "dag"), 1)
	if _, err := s.Run([]*Node{a, b}, NoRetry()); fault.AsError(err).Code != fault.CodeBlockedDependency {
		t.Fatalf("want cycle fault, got %v", err)
	}
	lonely := okNode("x", "X", "missing")
	if _, err := s.Run([]*Node{lonely}, NoRetry()); fault.AsError(err).Code != fault.CodeBlockedDependency {
		t.Fatalf("want unknown dependency fault, got %v", err)
	}
}

func TestConcurrentSiblings(t *testing.T) {
	s, _ := NewScheduler(filepath.Join(t.TempDir(), "dag"), 8)
	var nodes []*Node
	for i := 0; i < 16; i++ {
		name := "n" + string(rune('a'+i))
		nodes = append(nodes, okNode(name, name))
	}
	join := okNode("join", "J")
	for _, n := range nodes {
		join.Deps = append(join.Deps, n.Name)
	}
	nodes = append(nodes, join)
	results, err := s.Run(nodes, NoRetry())
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 17 {
		t.Fatalf("results = %d", len(results))
	}
}

func TestIdempotencyKeyReactsToInputs(t *testing.T) {
	n1 := &Node{Name: "n", Input: Interval{0, 5}, Config: "cfg"}
	n2 := &Node{Name: "n", Input: Interval{0, 6}, Config: "cfg"}
	if IdempotencyKey(n1, nil) == IdempotencyKey(n2, nil) {
		t.Fatal("different input intervals must yield different keys")
	}
	n3 := &Node{Name: "n", Input: Interval{0, 5}, Config: "cfg2"}
	if IdempotencyKey(n1, nil) == IdempotencyKey(n3, nil) {
		t.Fatal("different config must yield different keys")
	}
	n4 := &Node{Name: "n", Input: Interval{0, 5}, Config: "cfg", Deps: []string{"d"}}
	if IdempotencyKey(n1, nil) == IdempotencyKey(n4, map[string]string{"d": "s"}) {
		t.Fatal("dependency summary must enter the key")
	}
}
