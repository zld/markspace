package verify

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"mediakernel/internal/fault"
)

func TestBytesDeterministic(t *testing.T) {
	data := []byte("deterministic-media-bytes")
	d1 := Bytes(data)
	d2 := Bytes(data)
	if d1.SHA256 != d2.SHA256 || d1.Span != (Span{0, int64(len(data))}) {
		t.Fatalf("digests not stable: %+v %+v", d1, d2)
	}
	want := sha256.Sum256(data)
	if d1.SHA256 != hex.EncodeToString(want[:]) {
		t.Fatal("digest mismatch against stdlib")
	}
	if Bytes([]byte("other")).SHA256 == d1.SHA256 {
		t.Fatal("different inputs must hash differently")
	}
}

func TestReaderExactAndTruncated(t *testing.T) {
	d, err := Reader(strings.NewReader("abcdef"), 6)
	if err != nil {
		t.Fatal(err)
	}
	if d.SHA256 != Bytes([]byte("abcdef")).SHA256 {
		t.Fatal("reader digest mismatch")
	}
	// Request more bytes than available: truncation fault at the short-read pos.
	_, err = Reader(strings.NewReader("abc"), 6)
	fe := fault.AsError(err)
	if fe == nil || fe.Code != fault.CodeTruncatedContainer || fe.Offset != 3 {
		t.Fatalf("want truncation at offset 3, got %v", err)
	}
}

func TestSectionReaderSpan(t *testing.T) {
	raw := []byte("0123456789")
	d, err := SectionReader(bytes.NewReader(raw), 2, 4)
	if err != nil {
		t.Fatal(err)
	}
	if d.Span != (Span{2, 6}) || d.SHA256 != Bytes(raw[2:6]).SHA256 {
		t.Fatalf("section digest wrong: %+v", d)
	}
	if _, err := SectionReader(bytes.NewReader(raw), -1, 4); fault.AsError(err).Code != fault.CodeBadArgument {
		t.Fatalf("want bad argument, got %v", err)
	}
}

func TestCheckPassAndMismatch(t *testing.T) {
	d := Bytes([]byte("payload"))
	if err := Check(d, d.SHA256); err != nil {
		t.Fatalf("matching digest failed: %v", err)
	}
	err := Check(d, strings.Repeat("0", 64))
	fe := fault.AsError(err)
	if fe == nil || fe.Code != fault.CodeChecksumMismatch || fe.Offset != 0 {
		t.Fatalf("want mismatch at offset 0, got %v", err)
	}
}

func TestCombineOrderSensitive(t *testing.T) {
	a := Bytes([]byte("aaa"))
	b := Bytes([]byte("bbb"))
	c1 := Combine([]Digest{a, b})
	c2 := Combine([]Digest{a, b})
	if c1.SHA256 != c2.SHA256 {
		t.Fatal("same order must combine identically")
	}
	c3 := Combine([]Digest{b, a})
	if c3.SHA256 == c1.SHA256 {
		t.Fatal("combine must be order-sensitive")
	}
	if c1.Span != (Span{0, 3}) {
		t.Fatalf("combined span = %+v", c1.Span)
	}
}
