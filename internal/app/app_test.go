package app

import (
	"bytes"
	"strings"
	"testing"
)

func runToString(t *testing.T, opts DemoOptions) (string, int) {
	t.Helper()
	var buf bytes.Buffer
	opts.Stdout = &buf
	if opts.Stderr == nil {
		opts.Stderr = &bytes.Buffer{}
	}
	code, err := Demo(opts)
	if err != nil {
		t.Fatalf("Demo: %v", err)
	}
	return buf.String(), code
}

func TestDemoIsDeterministic(t *testing.T) {
	a, codeA := runToString(t, DemoOptions{Seed: 7, Recover: true})
	b, codeB := runToString(t, DemoOptions{Seed: 7, Recover: true})
	if a != b {
		t.Fatal("two runs of the same seed produced different output")
	}
	if codeA != codeB {
		t.Fatalf("exit codes differ: %d vs %d", codeA, codeB)
	}
	if codeA != 1 {
		t.Fatalf("damaged fixtures should exit 1, got %d", codeA)
	}
}

func TestHealthySampleHasNoAnomalies(t *testing.T) {
	out, _ := runToString(t, DemoOptions{Seed: 7, Recover: true})
	block := sampleBlock(out, "01-normal")
	if block == "" {
		t.Fatal("normal sample missing from report")
	}
	if !strings.Contains(block, "anomalies: 0 ") {
		t.Fatalf("healthy sample reported anomalies:\n%s", block)
	}
}

func TestDamagedSampleReportsAtLeastThreeClasses(t *testing.T) {
	out, _ := runToString(t, DemoOptions{Seed: 7, Recover: true})
	block := sampleBlock(out, "03-corrupt-unit")
	if block == "" {
		t.Fatal("corrupt sample missing")
	}
	for _, code := range []string{"SCAN_CORRUPT_UNIT", "INDEX_FRAME_TYPE_MISMATCH", "INDEX_SOURCE_SEQ_MISMATCH"} {
		if !strings.Contains(block, code) {
			t.Errorf("corrupt sample missing %s:\n%s", code, block)
		}
	}
	if !strings.Contains(block, "anomalies: 4 ") {
		t.Errorf("corrupt sample should report 4 anomalies:\n%s", block)
	}
}

func TestRecoverySampleCommitsExpectedInterval(t *testing.T) {
	out, _ := runToString(t, DemoOptions{Seed: 7, Recover: true})
	block := sampleBlock(out, "06-commit-interrupt")
	if block == "" {
		t.Fatal("recovery sample missing")
	}
	if !strings.Contains(block, "recovered-ranges:") {
		t.Fatalf("no recovered ranges:\n%s", block)
	}
	if !strings.Contains(block, "TXN_COMMIT_RECOVERED") {
		t.Fatalf("recovered commit not labelled as such:\n%s", block)
	}
	// The committed digest equals the pristine stream's digest, proving the
	// repair restored exactly the damaged interval.
	if !strings.Contains(block, "committed-sha256: b26bce5f15446dddd5c2188ecac0bd8f13c587b6886b3042cdd2e894fdc44d14") {
		t.Fatalf("recovery did not restore the pristine stream:\n%s", block)
	}
}

func TestSeedChangesOutput(t *testing.T) {
	a, _ := runToString(t, DemoOptions{Seed: 7})
	b, _ := runToString(t, DemoOptions{Seed: 8})
	if a == b {
		t.Fatal("different seeds produced identical output")
	}
}

func TestExitCodeMapping(t *testing.T) {
	if ExitCode(false, false) != 0 {
		t.Error("clean run must exit 0")
	}
	if ExitCode(true, false) != 1 {
		t.Error("anomalies must exit 1")
	}
	if ExitCode(false, true) != 2 || ExitCode(true, true) != 2 {
		t.Error("validation failure must exit 2")
	}
}

// sampleBlock extracts the text between a sample header and the next one.
func sampleBlock(out, name string) string {
	start := strings.Index(out, "sample: "+name+"\n")
	if start < 0 {
		return ""
	}
	rest := out[start+len("sample: "+name+"\n"):]
	if end := strings.Index(rest, "\nsample: "); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

func TestTamperedJournalIsExitTwo(t *testing.T) {
	var buf bytes.Buffer
	code, err := Demo(DemoOptions{Seed: 7, Recover: true, FaultTamperJournal: true, Stdout: &buf, Stderr: &buf})
	if err != nil {
		t.Fatalf("Demo: %v", err)
	}
	if code != 2 {
		t.Fatalf("tampered journal must exit 2, got %d\n%s", code, buf.String())
	}
	if !strings.Contains(buf.String(), "TXN_JOURNAL_CORRUPT") {
		t.Fatalf("report should name journal corruption:\n%s", buf.String())
	}
}
