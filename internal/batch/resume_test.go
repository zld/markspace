package batch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"regress/internal"
	"regress/internal/checkpoint"
)

func frags(n int) []Fragment {
	out := make([]Fragment, n)
	for i := range out {
		out[i] = Fragment{Index: i, Name: "frag-" + string(rune('a'+i)), Data: []byte{byte(i), 0xa5}}
	}
	return out
}

// compute hashes the fragment bytes into a stable output and counts calls.
func computeCounting(counts map[int]int) Compute {
	return func(f Fragment) ([]byte, error) {
		counts[f.Index]++
		sum := sha256.Sum256(f.Data)
		return []byte(hex.EncodeToString(sum[:])), nil
	}
}

func openIndex(t *testing.T) (*checkpoint.Index, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "index.db")
	idx, err := checkpoint.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return idx, path
}

func TestRunFullThenResume(t *testing.T) {
	idx, path := openIndex(t)
	counts := map[int]int{}
	first, err := Run(idx, frags(4), computeCounting(counts), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Recomputed != 4 || first.Resumed != 0 {
		t.Fatalf("first run: %+v", first)
	}
	for i := 0; i < 4; i++ {
		if counts[i] != 1 {
			t.Fatalf("fragment %d computed %d times", i, counts[i])
		}
	}

	reopened, err := checkpoint.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Run(reopened, frags(4), computeCounting(counts), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if second.Resumed != 4 || second.Recomputed != 0 {
		t.Fatalf("second run: %+v", second)
	}
	if second.Digest != first.Digest {
		t.Fatal("digest changed on resume")
	}
	for i := 0; i < 4; i++ {
		if counts[i] != 1 {
			t.Fatalf("fragment %d recomputed on resume", i)
		}
	}
}

func TestInterruptThenResumeRecomputesOnlyMissing(t *testing.T) {
	idx, path := openIndex(t)
	counts := map[int]int{}
	first, err := Run(idx, frags(5), computeCounting(counts), Options{InterruptAfter: 2})
	if err != nil {
		t.Fatal(err)
	}
	if !first.Interrupted || first.Recomputed != 2 {
		t.Fatalf("interrupted run: %+v", first)
	}

	reopened, err := checkpoint.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Run(reopened, frags(5), computeCounting(counts), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if second.Resumed != 2 || second.Recomputed != 3 {
		t.Fatalf("resume run: %+v", second)
	}
	for i := 0; i < 5; i++ {
		if counts[i] != 1 {
			t.Fatalf("fragment %d computed %d times total", i, counts[i])
		}
	}
	// The resumed result hashes must match a clean full run exactly.
	cleanIdx, _ := openIndex(t)
	clean, err := Run(cleanIdx, frags(5), computeCounting(map[int]int{}), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if clean.Digest != second.Digest {
		t.Fatal("resumed digest differs from a clean run")
	}
	for _, o := range second.Outcomes {
		want, ok := clean.ResultHashAt(o.Fragment)
		if !ok || want != o.OutputHash {
			t.Fatalf("fragment %d hash differs from clean run", o.Fragment)
		}
	}
}

func TestDamagedFragmentIsRecomputed(t *testing.T) {
	idx, path := openIndex(t)
	fs := frags(3)
	if _, err := Run(idx, fs, computeCounting(map[int]int{}), Options{}); err != nil {
		t.Fatal(err)
	}
	// Change fragment 1's bytes after it was committed.
	fs[1].Data = []byte{0xff, 0x00, 0x11}
	reopened, err := checkpoint.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[int]int{}
	summary, err := Run(reopened, fs, computeCounting(counts), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Resumed != 2 || summary.Recomputed != 1 {
		t.Fatalf("summary: %+v", summary)
	}
	if counts[1] != 1 || counts[0] != 0 || counts[2] != 0 {
		t.Fatalf("counts = %v", counts)
	}
	// The replaced block must survive a reopen and hash to the new result.
	again, err := checkpoint.Open(path)
	if err != nil {
		t.Fatalf("reopen after replace: %v", err)
	}
	entry, ok := again.Entry(1)
	if !ok {
		t.Fatal("fragment 1 missing after replace")
	}
	var p payload
	if err := json.Unmarshal(entry.Result, &p); err != nil {
		t.Fatal(err)
	}
	dataSum := sha256.Sum256(fs[1].Data)
	output := []byte(hex.EncodeToString(dataSum[:]))
	outSum := sha256.Sum256(output)
	if p.OutputHash != hex.EncodeToString(outSum[:]) {
		t.Fatalf("stored output hash = %s, want %s", p.OutputHash, hex.EncodeToString(outSum[:]))
	}
	if p.SourceHash != fs[1].SourceHash() {
		t.Fatalf("stored source hash = %s, want %s", p.SourceHash, fs[1].SourceHash())
	}
}

func TestRecoverIndexQuarantinesCorruptFile(t *testing.T) {
	idx, path := openIndex(t)
	if _, err := Run(idx, frags(2), computeCounting(map[int]int{}), Options{}); err != nil {
		t.Fatal(err)
	}
	// Truncate the file to simulate an interrupted append or disk damage.
	data, _ := os.ReadFile(path)
	os.WriteFile(path, data[:len(data)-5], 0o644)
	recovered, rebuilt, quarantine, err := RecoverIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	if !rebuilt || quarantine == "" {
		t.Fatalf("rebuilt=%v quarantine=%q", rebuilt, quarantine)
	}
	if recovered.Len() != 0 {
		t.Fatalf("recovered index should be empty, has %d", recovered.Len())
	}
	if _, err := os.Stat(quarantine); err != nil {
		t.Fatalf("quarantine file missing: %v", err)
	}
	// A full rerun must reproduce the clean digest.
	summary, err := Run(recovered, frags(2), computeCounting(map[int]int{}), Options{})
	if err != nil {
		t.Fatal(err)
	}
	clean, _ := openIndex(t)
	want, _ := Run(clean, frags(2), computeCounting(map[int]int{}), Options{})
	if summary.Digest != want.Digest {
		t.Fatal("rebuilt digest differs from clean run")
	}
}

func TestRunDeterministic(t *testing.T) {
	digests := make([]string, 3)
	for i := range digests {
		idx, _ := openIndex(t)
		s, err := Run(idx, frags(4), computeCounting(map[int]int{}), Options{})
		if err != nil {
			t.Fatal(err)
		}
		digests[i] = s.Digest
	}
	for i := 1; i < len(digests); i++ {
		if digests[i] != digests[0] {
			t.Fatal("digest not deterministic")
		}
	}
}

func TestRunRejectsBadInput(t *testing.T) {
	idx, _ := openIndex(t)
	if _, err := Run(idx, nil, nil, Options{}); core.CodeOf(err) != core.CodeParamInvalid {
		t.Fatalf("nil compute code = %q", core.CodeOf(err))
	}
	if _, err := Run(idx, nil, computeCounting(nil), Options{InterruptAfter: -1}); core.CodeOf(err) != core.CodeParamInvalid {
		t.Fatalf("negative interrupt code = %q", core.CodeOf(err))
	}
	dup := []Fragment{{Index: 0, Data: []byte{1}}, {Index: 0, Data: []byte{2}}}
	if _, err := Run(idx, dup, computeCounting(nil), Options{}); core.CodeOf(err) != core.CodeParamInvalid {
		t.Fatalf("duplicate code = %q", core.CodeOf(err))
	}
}
