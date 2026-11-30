package checkpoint

import (
	"os"
	"path/filepath"
	"testing"

	"regress/internal"
)

func openTemp(t *testing.T) (*Index, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "index.db")
	idx, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return idx, path
}

func TestOpenMissingIsEmpty(t *testing.T) {
	idx, path := openTemp(t)
	if idx.Len() != 0 {
		t.Fatalf("len = %d", idx.Len())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("Open should not create the file")
	}
}

func TestPutAndReopen(t *testing.T) {
	idx, path := openTemp(t)
	for f := 0; f < 3; f++ {
		if err := idx.Put(f, []byte{byte(f), 0xaa}); err != nil {
			t.Fatal(err)
		}
	}
	if idx.Len() != 3 {
		t.Fatalf("len = %d", idx.Len())
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Len() != 3 {
		t.Fatalf("reopened len = %d", reopened.Len())
	}
	if reopened.Digest() != idx.Digest() {
		t.Fatal("digest mismatch after reopen")
	}
	if got := reopened.Fragments(); got[0] != 0 || got[2] != 2 {
		t.Fatalf("fragments = %v", got)
	}
}

func TestPutIsIdempotent(t *testing.T) {
	idx, path := openTemp(t)
	if err := idx.Put(1, []byte("original")); err != nil {
		t.Fatal(err)
	}
	info1, _ := os.Stat(path)
	// A second Put with different data must not change a committed block.
	if err := idx.Put(1, []byte("different")); err != nil {
		t.Fatal(err)
	}
	info2, _ := os.Stat(path)
	if info1.Size() != info2.Size() {
		t.Fatal("committed block was rewritten")
	}
	e, _ := idx.Entry(1)
	if string(e.Result) != "original" {
		t.Fatalf("result = %q", e.Result)
	}
}

func TestTruncatedIndexIsReported(t *testing.T) {
	idx, path := openTemp(t)
	idx.Put(0, []byte("hello"))
	idx.Put(1, []byte("world"))
	data, _ := os.ReadFile(path)
	// Cut in the middle of the second block.
	cut := data[:len(data)-10]
	os.WriteFile(path, cut, 0o644)
	_, err := Open(path)
	if core.CodeOf(err) != core.CodeIndexTruncated {
		t.Fatalf("code = %q, want %q", core.CodeOf(err), core.CodeIndexTruncated)
	}
	if core.OffsetOf(err) <= 0 {
		t.Fatalf("offset = %d, want the block start", core.OffsetOf(err))
	}
}

func TestTruncatedHeaderIsReported(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	os.WriteFile(path, []byte{'R', 'G'}, 0o644)
	_, err := Open(path)
	if core.CodeOf(err) != core.CodeIndexTruncated {
		t.Fatalf("code = %q", core.CodeOf(err))
	}
}

func TestCorruptBlockIsDetected(t *testing.T) {
	idx, path := openTemp(t)
	idx.Put(0, []byte("payload-one"))
	idx.Put(1, []byte("payload-two"))
	data, _ := os.ReadFile(path)
	// Flip one byte inside the first block's payload.
	firstBlock := HeaderSize
	payloadStart := firstBlock + 4 + 32 + 4
	data[payloadStart+2] ^= 0xff
	os.WriteFile(path, data, 0o644)
	_, err := Open(path)
	if core.CodeOf(err) != core.CodeIndexCorrupt {
		t.Fatalf("code = %q, want %q", core.CodeOf(err), core.CodeIndexCorrupt)
	}
}

func TestBadMagic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	os.WriteFile(path, append([]byte("XXXX"), make([]byte, 8)...), 0o644)
	_, err := Open(path)
	if core.CodeOf(err) != core.CodeIndexCorrupt {
		t.Fatalf("code = %q", core.CodeOf(err))
	}
}

func TestDigestIsStableAndOrdered(t *testing.T) {
	makeIdx := func(order []int) string {
		idx, _ := openTemp(t)
		for _, f := range order {
			idx.Put(f, []byte{byte(f)})
		}
		return idx.Digest()
	}
	a := makeIdx([]int{0, 1, 2})
	b := makeIdx([]int{0, 1, 2})
	if a != b {
		t.Fatal("digest should be deterministic")
	}
	c := makeIdx([]int{2, 0, 1})
	if a != c {
		t.Fatal("digest should be independent of commit order")
	}
	d := makeIdx([]int{0, 1})
	if a == d {
		t.Fatal("digest should change with fragment set")
	}
}

func TestRejectsBadInput(t *testing.T) {
	idx, _ := openTemp(t)
	if err := idx.Put(-1, nil); core.CodeOf(err) != core.CodeParamInvalid {
		t.Fatalf("code = %q", core.CodeOf(err))
	}
	if err := idx.Put(0, make([]byte, MaxResult+1)); core.CodeOf(err) != core.CodeParamInvalid {
		t.Fatalf("code = %q", core.CodeOf(err))
	}
}
