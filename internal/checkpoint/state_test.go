package checkpoint

import (
	"path/filepath"
	"testing"
)

func TestMarkAndReuse(t *testing.T) {
	cp, err := Load(filepath.Join(t.TempDir(), "cp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.MarkCompleted(NodeState{
		NodeKey: "scan-a", TaskKey: "tk-1", InputDigest: "in-1",
		OutputPath: "out/a.bin", OutputSum: "sum-1", Attempts: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if !cp.Reusable("scan-a", "tk-1", "in-1") {
		t.Fatal("identical task+input must be reusable")
	}
	if cp.Reusable("scan-a", "tk-2", "in-1") {
		t.Fatal("changed task key must invalidate reuse")
	}
	if cp.Reusable("scan-a", "tk-1", "in-2") {
		t.Fatal("changed input digest must invalidate reuse")
	}
	if cp.Reusable("missing", "tk-1", "in-1") {
		t.Fatal("unknown node cannot be reusable")
	}
}

func TestPersistenceAcrossReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cp.json")
	cp, _ := Load(path)
	if err := cp.MarkCompleted(NodeState{NodeKey: "n1", TaskKey: "k", InputDigest: "d"}); err != nil {
		t.Fatal(err)
	}
	if err := cp.MarkFailed("n2"); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Reusable("n1", "k", "d") || reloaded.ReusableCount() != 1 {
		t.Fatal("completed state did not survive reload")
	}
	if len(reloaded.State.Failed) != 1 || reloaded.State.Failed[0] != "n2" {
		t.Fatal("failed list did not survive reload")
	}
}

func TestInvalidateDownstream(t *testing.T) {
	cp, _ := Load(filepath.Join(t.TempDir(), "cp.json"))
	// Graph: scan-a -> enc-a -> pack-a ; scan-b -> enc-b (separate branch).
	for _, ns := range []NodeState{
		{NodeKey: "scan-a", TaskKey: "k", InputDigest: "da"},
		{NodeKey: "enc-a", TaskKey: "k", InputDigest: "da"},
		{NodeKey: "pack-a", TaskKey: "k", InputDigest: "da"},
		{NodeKey: "scan-b", TaskKey: "k", InputDigest: "db"},
		{NodeKey: "enc-b", TaskKey: "k", InputDigest: "db"},
	} {
		if err := cp.MarkCompleted(ns); err != nil {
			t.Fatal(err)
		}
	}
	downstream := map[string][]string{
		"scan-a": {"enc-a"},
		"enc-a":  {"pack-a"},
		"scan-b": {"enc-b"},
	}
	if err := cp.Invalidate([]string{"scan-a"}, downstream); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"scan-a", "enc-a", "pack-a"} {
		if cp.Reusable(gone, "k", "da") {
			t.Errorf("downstream node %s should be invalidated", gone)
		}
	}
	for _, kept := range []string{"scan-b", "enc-b"} {
		if !cp.Reusable(kept, "k", "db") {
			t.Errorf("unrelated branch node %s must survive", kept)
		}
	}
}

func TestFailedNodeNeverReusable(t *testing.T) {
	cp, _ := Load(filepath.Join(t.TempDir(), "cp.json"))
	if err := cp.MarkFailed("boom"); err != nil {
		t.Fatal(err)
	}
	if cp.Reusable("boom", "k", "d") {
		t.Fatal("failed node must not be reusable")
	}
}
