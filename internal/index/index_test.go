package index

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"continuity/internal/fingerprint"
	"continuity/internal/plan"
)

func fp(content, container, meta string) fingerprint.Fingerprint {
	return fingerprint.Fingerprint{
		Path: "mem://seg.mp4", Size: 100,
		WholeHash: "w-" + content + container + meta,
		ContentHash: "c-" + content, ContainerHash: "box-" + container,
		MetadataHash: "m-" + meta,
	}
}

func TestLifecycleAndIllegalTransition(t *testing.T) {
	j, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := Entry{ID: "s1", SourcePath: "mem://seg.mp4", Fingerprint: fp("1", "1", "1"), ParamsHash: "p"}
	if err := j.Upsert(e); err != nil {
		t.Fatal(err)
	}
	if got, _ := j.Get("s1"); got.State != plan.StatePending || got.Attempts != 0 {
		t.Fatalf("upsert must be pending: %+v", got)
	}
	if err := j.Transition("s1", plan.StateRunning); err != nil {
		t.Fatal(err)
	}
	if err := j.Transition("s1", plan.StateRendered); err != nil {
		t.Fatal(err)
	}
	if err := j.RecordOutput("s1", "out.bin", "deadbeef", 42); err == nil {
		t.Fatal("RecordOutput only valid from Running")
	}
	// Re-open: journal persisted.
	dir := filepath.Dir(j.path)
	j2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := j2.Get("s1")
	if got.State != plan.StateRendered || got.Attempts != 1 {
		t.Fatalf("durable state wrong: %+v", got)
	}
	if err := j2.Transition("s1", plan.StateCommitted); err != nil {
		t.Fatal(err)
	}
	if err := j2.Transition("s1", plan.StatePending); err == nil {
		t.Fatal("committed is terminal")
	}
}

func TestReconcileContentAndStructural(t *testing.T) {
	j, _ := Open(t.TempDir())
	mk := func(id string, f fingerprint.Fingerprint) {
		if err := j.Upsert(Entry{ID: id, SourcePath: f.Path, Fingerprint: f, ParamsHash: "p"}); err != nil {
			t.Fatal(err)
		}
	}
	mk("content", fp("A", "1", "1"))
	mk("container", fp("A", "1", "1"))
	mk("meta", fp("A", "1", "1"))
	mk("same", fp("A", "1", "1"))
	if err := j.Transition("same", plan.StateRunning); err != nil {
		t.Fatal(err)
	}

	fresh := map[string]fingerprint.Fingerprint{
		"content":   fp("B", "1", "1"), // payload changed
		"container": fp("A", "2", "1"), // box structure changed
		"meta":      fp("A", "1", "2"), // metadata changed
		"same":      fp("A", "1", "1"), // unchanged
	}
	contentStale, structuralStale, err := j.Reconcile(fresh)
	if err != nil {
		t.Fatal(err)
	}
	if len(contentStale) != 1 || contentStale[0] != "content" {
		t.Fatalf("content stale set wrong: %v", contentStale)
	}
	if len(structuralStale) != 2 {
		t.Fatalf("container+meta must be structural stale, got %v", structuralStale)
	}
	if e, _ := j.Get("same"); e.State != plan.StateRunning {
		t.Fatal("unchanged entry must keep its recorded state")
	}
	// Content staleness must have cleared output references.
	if e, _ := j.Get("content"); e.OutputSHA256 != "" {
		t.Fatal("content-stale entry must drop output digest")
	}
}

func TestCheckFingerprintClassification(t *testing.T) {
	base := fp("A", "1", "1")
	cases := []struct {
		fresh fingerprint.Fingerprint
		want  Staleness
	}{
		{base, StaleNone},
		{fp("B", "1", "1"), StaleContent},
		{fp("A", "2", "1"), StaleContainer},
		{fp("A", "1", "2"), StaleMetadata},
	}
	for _, c := range cases {
		if got := CheckFingerprint(base, c.fresh); got != c.want {
			t.Fatalf("classify got %d want %d", got, c.want)
		}
	}
}

func TestDeterministicAndCorruptJournal(t *testing.T) {
	dir := t.TempDir()
	j, _ := Open(dir)
	for _, id := range []string{"z", "a", "m"} {
		_ = j.Upsert(Entry{ID: id, Fingerprint: fp(id, "1", "1"), ParamsHash: "p"})
	}
	raw1, _ := readJournal(j.path)
	// Rewriting the unchanged document must be byte-stable.
	if err := j.persist(); err != nil {
		t.Fatal(err)
	}
	raw2, _ := readJournal(j.path)
	if string(raw1) != string(raw2) {
		t.Fatal("journal persistence must be deterministic")
	}
	if !parses(raw1) {
		t.Fatal("journal must be valid JSON")
	}
	// Corrupt the file and expect a state error.
	_ = writeJournal(j.path, []byte("{not json"))
	if _, err := Open(dir); err == nil {
		t.Fatal("corrupt journal must surface an error")
	}
}

func readJournal(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func writeJournal(path string, b []byte) error {
	return os.WriteFile(path, b, 0o644)
}

func parses(raw []byte) bool {
	var d document
	return json.Unmarshal(raw, &d) == nil
}
