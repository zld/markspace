package task

import (
	"errors"
	"testing"

	"mediacross/internal/report"
)

func graphOf(t *testing.T, nodes ...Node) *Graph {
	t.Helper()
	g, err := NewGraph(nodes)
	if err != nil {
		t.Fatalf("NewGraph: %v", err)
	}
	return g
}

func TestGraphOrdersDeterministically(t *testing.T) {
	g := graphOf(t,
		Node{ID: "c", Deps: []string{"a", "b"}, Fn: okFn("c")},
		Node{ID: "b", Deps: []string{"a"}, Fn: okFn("b")},
		Node{ID: "a", Fn: okFn("a")},
	)
	want := []string{"a", "b", "c"}
	got := g.Order()
	if len(got) != len(want) {
		t.Fatalf("order = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
	// A second graph built from a shuffled declaration order must produce the
	// same execution order.
	g2 := graphOf(t,
		Node{ID: "a", Fn: okFn("a")},
		Node{ID: "b", Deps: []string{"a"}, Fn: okFn("b")},
		Node{ID: "c", Deps: []string{"a", "b"}, Fn: okFn("c")},
	)
	if fmtOrder(g2.Order()) != fmtOrder(got) {
		t.Fatalf("order depends on declaration order: %v vs %v", g2.Order(), got)
	}
}

func fmtOrder(o []string) string {
	s := ""
	for _, v := range o {
		s += v
	}
	return s
}

func okFn(d string) Func { return func() (string, error) { return d, nil } }

func TestGraphRejectsCyclesAndUnknownDeps(t *testing.T) {
	if _, err := NewGraph([]Node{
		{ID: "a", Deps: []string{"b"}, Fn: okFn("a")},
		{ID: "b", Deps: []string{"a"}, Fn: okFn("b")},
	}); err == nil {
		t.Fatal("cycle must be rejected")
	}
	if _, err := NewGraph([]Node{
		{ID: "a", Deps: []string{"ghost"}, Fn: okFn("a")},
	}); err == nil {
		t.Fatal("unknown dependency must be rejected")
	}
	if _, err := NewGraph([]Node{{ID: "a", Fn: okFn("a")}, {ID: "a", Fn: okFn("a")}}); err == nil {
		t.Fatal("duplicate id must be rejected")
	}
}

func TestIdempotencyKeyDependsOnParamsAndDeps(t *testing.T) {
	g := graphOf(t,
		Node{ID: "a", Params: "one", Fn: okFn("a1")},
		Node{ID: "b", Deps: []string{"a"}, Params: "two", Fn: okFn("b1")},
	)
	keys := map[string]string{}
	k1, err := g.Key("a", keys)
	if err != nil {
		t.Fatal(err)
	}
	keys["a"] = k1
	k2, _ := g.Key("b", keys)
	if k1 == k2 {
		t.Fatal("keys must differ across nodes")
	}
	// Changing parameters changes the key.
	g2 := graphOf(t, Node{ID: "a", Params: "changed", Fn: okFn("a1")})
	k1b, _ := g2.Key("a", map[string]string{})
	if k1b == k1 {
		t.Fatal("key must depend on params")
	}
	// Changing an upstream key changes the downstream key.
	g3 := graphOf(t,
		Node{ID: "a", Params: "one", Fn: okFn("a1")},
		Node{ID: "b", Deps: []string{"a"}, Params: "two", Fn: okFn("b1")},
	)
	k2b, _ := g3.Key("b", map[string]string{"a": "different"})
	if k2b == k2 {
		t.Fatal("key must depend on dependency keys")
	}
}

func TestExecuteReusesCommittedSideEffects(t *testing.T) {
	calls := 0
	nodes := []Node{
		{ID: "write", Params: "p", Fn: func() (string, error) { calls++; return "d", nil }},
		{ID: "use", Deps: []string{"write"}, Params: "q", Fn: func() (string, error) { return "u", nil }},
	}
	g := graphOf(t, nodes...)
	ledger := NewMemoryLedger()
	first := g.Execute(ledger)
	if o, _ := first.Outcome("write"); o.Reused {
		t.Fatal("first run must not reuse")
	}
	second := g.Execute(ledger)
	if o, _ := second.Outcome("write"); !o.Reused {
		t.Fatal("second run must reuse the committed side effect")
	}
	if calls != 1 {
		t.Fatalf("side effect ran %d times, want 1", calls)
	}
	if ledger.PutCount != 2 {
		t.Fatalf("ledger writes = %d, want 2", ledger.PutCount)
	}
}

func TestFailureBlocksDependentsAndReportsFirst(t *testing.T) {
	boom := errors.New("encode exploded")
	g := graphOf(t,
		Node{ID: "root", Params: "r", Fn: func() (string, error) { return "", boom }},
		Node{ID: "mid", Deps: []string{"root"}, Params: "m", Fn: okFn("m")},
		Node{ID: "leaf", Deps: []string{"mid"}, Params: "l", Fn: okFn("l")},
		Node{ID: "independent", Params: "i", Fn: okFn("i")},
	)
	run := g.Execute(NewMemoryLedger())
	if o, _ := run.Outcome("root"); o.Status != StatusFailed {
		t.Fatalf("root status = %v", o.Status)
	}
	if o, _ := run.Outcome("mid"); o.Status != StatusBlocked {
		t.Fatalf("mid status = %v", o.Status)
	}
	if o, _ := run.Outcome("leaf"); o.Status != StatusBlocked {
		t.Fatalf("leaf status = %v", o.Status)
	}
	if o, _ := run.Outcome("independent"); o.Status != StatusOK {
		t.Fatalf("independent status = %v", o.Status)
	}
	if run.FirstBlocked == nil || run.FirstBlocked.ID != "mid" {
		t.Fatalf("first blocked = %+v", run.FirstBlocked)
	}
	if run.FirstBlocked.FailedDep != "root" {
		t.Fatalf("failed dep = %q", run.FirstBlocked.FailedDep)
	}
	rep := run.BlockedReport()
	f := report.AsFault(rep)
	if f == nil || f.Class != report.ClassDependencyBlocked {
		t.Fatalf("blocked report = %v", rep)
	}
}

func TestRetryRecoversWithoutRepeatingWrites(t *testing.T) {
	attempts := map[string]int{}
	var writeCalls int
	flaky := func() (string, error) {
		attempts["flaky"]++
		if attempts["flaky"] == 1 {
			return "", errors.New("transient")
		}
		return "flaky-ok", nil
	}
	nodes := []Node{
		{ID: "ingest", Params: "in", Fn: func() (string, error) { writeCalls++; return "ingest-ok", nil }},
		{ID: "transform", Deps: []string{"ingest"}, Params: "t", Fn: flaky},
		{ID: "publish", Deps: []string{"transform"}, Params: "p", Fn: func() (string, error) {
			writeCalls++
			return "publish-ok", nil
		}},
	}
	g := graphOf(t, nodes...)
	ledger := NewMemoryLedger()
	initial := g.Execute(ledger)
	if _, failed := initial.Failed(); !failed {
		t.Fatal("expected initial failure")
	}
	rec, err := Retry(initial, g, ledger)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Recovered {
		t.Fatalf("recovery = %s", rec.Describe())
	}
	// ingest and publish each ran once; only transform retried.
	if writeCalls != 2 {
		t.Fatalf("committed side effects ran %d times, want 2", writeCalls)
	}
	if attempts["flaky"] != 2 {
		t.Fatalf("flaky attempts = %d, want 2", attempts["flaky"])
	}
	// A clean run of the same graph yields identical digests.
	cleanLedger := NewMemoryLedger()
	attempts["flaky"] = 1 // make the clean run succeed first time
	clean := g.Execute(cleanLedger)
	recDigests := fmtDigests(rec.Retried)
	cleanDigests := fmtDigests(clean)
	if recDigests != cleanDigests {
		t.Fatalf("recovered digests differ from clean run:\n%s\n%s", recDigests, cleanDigests)
	}
}

func fmtDigests(r *Run) string {
	s := ""
	for _, d := range r.Digests() {
		s += d + "\n"
	}
	return s
}

func TestRetryReproducesPersistentFailure(t *testing.T) {
	g := graphOf(t,
		Node{ID: "a", Params: "a", Fn: func() (string, error) { return "", errors.New("permanent") }},
		Node{ID: "b", Deps: []string{"a"}, Params: "b", Fn: okFn("b")},
	)
	ledger := NewMemoryLedger()
	initial := g.Execute(ledger)
	rec, err := Retry(initial, g, ledger)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Recovered || !rec.Reproduced {
		t.Fatalf("recovery = %s", rec.Describe())
	}
	if rec.RootCause != "a" {
		t.Fatalf("root cause = %s", rec.RootCause)
	}
	if _, err := Retry(g.Execute(ledger), g, ledger); err != ErrNoRecovery {
		// Second retry sees the same persistent failure, so it still returns a
		// recovery; only a run with no failure yields ErrNoRecovery.
		if err != nil && err != ErrNoRecovery {
			t.Fatalf("unexpected err: %v", err)
		}
	}
}

func TestLedgerRejectsChangedDigest(t *testing.T) {
	l := NewMemoryLedger()
	if err := l.Put(Record{Key: "k", Digest: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Put(Record{Key: "k", Digest: "a"}); err != nil {
		t.Fatalf("idempotent put should succeed: %v", err)
	}
	if err := l.Put(Record{Key: "k", Digest: "b"}); err == nil {
		t.Fatal("changed digest under the same key must be rejected")
	}
}
