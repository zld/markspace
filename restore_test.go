package archive

import (
	"os"
	"path/filepath"
	"testing"
)

func analyzeFaults(t *testing.T, seed int64) (*Analysis, Files, Params) {
	t.Helper()
	p := Params{Budget: 4096}.Normalized()
	f := ScenarioFiles(seed, ScenarioFaults)
	a := ScanInputs(f, p)
	a.Validate()
	return a, f, p
}

func TestRestoreOnlyValidatedBlocks(t *testing.T) {
	a, _, p := analyzeFaults(t, 7)
	r := Restore(a, RecoveryOptions{Params: p, Budget: 4096, Part: "media"})
	if r.RestoredCnt == 0 {
		t.Fatal("no blocks restored")
	}
	if r.Failed == 0 {
		t.Fatal("corrupt cluster blocks must fail, not silently copy")
	}
	// A failed block's bytes must never appear in the restored output.
	for i, b := range r.StatusBy {
		if r.Blocks[i].Conclusion != ConclusionRestored {
			continue
		}
		if !b.Valid {
			t.Fatalf("restored an invalid block at offset %d", b.Offset)
		}
		if b.Frame == nil {
			t.Fatalf("restored a block with no frame at offset %d", b.Offset)
		}
	}
	// The restored length must equal the sum of the restored frames.
	var want int64
	for i, b := range r.StatusBy {
		if r.Blocks[i].Conclusion == ConclusionRestored {
			want += int64(len(b.Frame))
		}
	}
	if want != r.RestoredBytes {
		t.Fatalf("restored bytes=%d want %d", r.RestoredBytes, want)
	}
}

func TestRestoreUnknownBoundaryNotRead(t *testing.T) {
	// Truncated unknown-size input: no restored block may reference bytes
	// beyond the input, and the truncated cluster's blocks are skipped.
	f := ScenarioFiles(7, ScenarioFaults)
	a := ScanInputs(f, Params{Budget: 4096}.Normalized())
	a.Validate()
	r := Restore(a, RecoveryOptions{Params: Params{Budget: 4096}.Normalized(), Budget: 4096, Part: "media"})
	for i, b := range r.StatusBy {
		if r.Blocks[i].Conclusion != ConclusionRestored {
			continue
		}
		if b.Offset+int64(b.Size) > int64(len(f.Media)) {
			t.Fatalf("block at %d extends past input", b.Offset)
		}
	}
}

func TestRestoreBudgetDefers(t *testing.T) {
	a, _, p := analyzeFaults(t, 3)
	full := Restore(a, RecoveryOptions{Params: p, Budget: 1 << 20, Part: "media"})
	tight := Restore(a, RecoveryOptions{Params: p, Budget: 64, Part: "media"})
	if tight.Deferred == 0 {
		t.Fatal("tight budget did not defer anything")
	}
	if tight.RestoredBytes > 64 {
		t.Fatalf("spent %d over budget 64", tight.RestoredBytes)
	}
	if full.RestoredBytes <= tight.RestoredBytes {
		t.Fatal("larger budget must restore more")
	}
	if full.Budget.SpentBytes != full.RestoredBytes {
		t.Fatalf("plan spent=%d restored=%d", full.Budget.SpentBytes, full.RestoredBytes)
	}
}

func TestRestoreResumeDoesNotRewrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "restored.bin")
	a, _, p := analyzeFaults(t, 7)

	first := Restore(a, RecoveryOptions{Params: p, Budget: 4096, Part: "media"})
	if err := AppendRestored(path, first.NewBytes); err != nil {
		t.Fatal(err)
	}
	already := map[string]bool{}
	for _, c := range first.Clusters {
		already[c.Key] = true
	}
	second := Restore(a, RecoveryOptions{Params: p, Budget: 4096, Part: "media", Already: already})
	if len(second.NewBytes) != 0 {
		t.Fatalf("resume rewrote %d bytes", len(second.NewBytes))
	}
	if _, err := CommitRestored(path, first.RestoredBytes); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(got)) != first.RestoredBytes {
		t.Fatalf("file size %d want %d", len(got), first.RestoredBytes)
	}
}

func TestCommitRestoredTruncatesCrashResidue(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "restored.bin")
	a, _, p := analyzeFaults(t, 7)
	r := Restore(a, RecoveryOptions{Params: p, Budget: 4096, Part: "media"})
	if err := AppendRestored(path, r.NewBytes); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash after appending a cluster whose checkpoint never
	// committed: the extra bytes are not part of the committed prefix.
	committed := int64(len(r.NewBytes)) - 16
	if _, err := CommitRestored(path, committed); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != committed {
		t.Fatalf("size=%d want %d", info.Size(), committed)
	}
}

func TestEntriesHalfOpenAndSummaries(t *testing.T) {
	a, _, p := analyzeFaults(t, 7)
	r := Restore(a, RecoveryOptions{Params: p, Budget: 4096, Part: "media"})
	e := BuildEntries(a.MediaAnomalies(), a.RTPAnomalies, r.Budget.Anomalies, r.StatusBy, r.Blocks, a.Media.Clusters)
	if len(e) < 2 {
		t.Fatalf("expected at least checksum and truncation entries, got %d", len(e))
	}
	for _, en := range e {
		if en.Interval.End < en.Interval.Start {
			t.Fatalf("invalid interval %+v", en.Interval)
		}
	}
	checksum := false
	for _, en := range e {
		if hasCode(en.Codes, CodeChecksumMismatch) {
			checksum = true
			if en.Expected == "" || en.Actual == "" {
				t.Fatal("checksum entry needs expected and actual")
			}
		}
	}
	if !checksum {
		t.Fatal("no checksum entry")
	}
}
