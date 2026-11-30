package checkpoint

import (
	"path/filepath"
	"testing"
)

func TestPendingBeforeDoneLifecycle(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	st.MarkPending("a", "hash-a", "out/a.bin")
	if st.IsDone("a") || !st.IsPending("a") {
		t.Fatal("asset must be pending before transform")
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	// simulate an interruption: reload, pending asset is NOT done
	reloaded, err := Open(dir, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.IsDone("a") || !reloaded.IsPending("a") {
		t.Fatal("interrupted run must keep uncommitted asset pending")
	}

	// after output commit, mark done and persist again
	if err := reloaded.MarkDone("a"); err != nil {
		t.Fatal(err)
	}
	if err := reloaded.Save(); err != nil {
		t.Fatal(err)
	}
	done, pending, failed := reloaded.Counts()
	if done != 1 || pending != 0 || failed != 0 {
		t.Fatalf("counts = %d/%d/%d", done, pending, failed)
	}

	// final reload: confirmed asset remains done and is skippable
	final, err := Open(dir, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	if !final.IsDone("a") {
		t.Fatal("confirmed state must survive a resume")
	}
}

func TestMarkDoneWithoutPendingRejected(t *testing.T) {
	st, _ := Open(t.TempDir(), "run")
	if err := st.MarkDone("ghost"); err == nil {
		t.Fatal("marking an unregistered asset done must fail")
	}
}

func TestFailurePreservesCompletedState(t *testing.T) {
	dir := t.TempDir()
	st, _ := Open(dir, "run")
	st.MarkPending("a", "h1", "")
	if err := st.MarkDone("a"); err != nil {
		t.Fatal(err)
	}
	st.MarkPending("b", "h2", "")
	st.MarkFailed("b")
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	reloaded, _ := Open(dir, "run")
	if !reloaded.IsDone("a") {
		t.Fatal("completed asset must remain done after a sibling failure")
	}
	done, _, failed := reloaded.Counts()
	if done != 1 || failed != 1 {
		t.Fatalf("counts after failure = done %d failed %d", done, failed)
	}
}

func TestNewRunIDStartsFresh(t *testing.T) {
	dir := t.TempDir()
	st, _ := Open(dir, "run-A")
	st.MarkPending("a", "h", "")
	if err := st.MarkDone("a"); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	other, err := Open(filepath.Join(dir), "run-B")
	if err != nil {
		t.Fatal(err)
	}
	if other.IsDone("a") {
		t.Fatal("a different run ID must not inherit prior state")
	}
}
