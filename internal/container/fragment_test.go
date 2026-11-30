package container

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"
)

func sampleSpec() FragmentSpec {
	return FragmentSpec{
		Index: 3, TrackID: 1, BaseMediaDecodeTime: 9000,
		Data: []byte("the-quick-brown-fragment-payload"), HasLoss: false,
	}
}

func TestBuildInspectVerifyRoundTrip(t *testing.T) {
	spec := sampleSpec()
	raw, err := BuildFragment(spec)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw, []byte("\x00\x00\x00\x18ftyp")) {
		t.Fatal("output must start with an ftyp box")
	}
	info, err := VerifyFragment(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("verify failed: %v", err)
	}
	if info.MoofCount != 1 || info.SampleCount != 1 {
		t.Fatalf("box structure wrong: %+v", info)
	}
	if info.TrackID != 1 || info.Index != 3 {
		t.Fatalf("identity wrong: %+v", info)
	}
	if info.DataLen != len(spec.Data) || info.BaseMediaDecodeTime != 9000 {
		t.Fatalf("sample/time wrong: %+v", info)
	}
	if info.HasLoss {
		t.Fatal("fragment has no loss")
	}
	// Recomputed checksum equals the independently computed digest.
	want := sha256Sum(spec.Data)
	if info.Checksum != want {
		t.Fatalf("checksum = %s, want %s", info.Checksum, want)
	}
}

func TestChecksumTamperingDetected(t *testing.T) {
	raw, err := BuildFragment(sampleSpec())
	if err != nil {
		t.Fatal(err)
	}
	// Flip a byte inside the mdat payload region.
	tampered := bytes.Clone(raw)
	idx := bytes.Index(tampered, []byte("brown"))
	if idx < 0 {
		t.Fatal("payload marker not found")
	}
	tampered[idx] ^= 0xFF
	if _, err := VerifyFragment(bytes.NewReader(tampered)); !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("want ErrDigestMismatch, got %v", err)
	}
}

func TestLossMarkerRoundTrips(t *testing.T) {
	spec := sampleSpec()
	spec.HasLoss = true
	raw, err := BuildFragment(spec)
	if err != nil {
		t.Fatal(err)
	}
	info, err := VerifyFragment(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasLoss {
		t.Fatal("loss marker must survive encapsulation")
	}
}

func TestInvalidChecksumRejected(t *testing.T) {
	spec := sampleSpec()
	spec.Checksum = "not-a-real-checksum"
	if _, err := BuildFragment(spec); err == nil {
		t.Fatal("malformed checksum must be rejected")
	}
}

func TestWriteFileAtomicRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "frag.m4s")
	if err := WriteFile(path, sampleSpec()); err != nil {
		t.Fatal(err)
	}
	raw, err := readFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyFragment(bytes.NewReader(raw)); err != nil {
		t.Fatalf("file fragment must verify: %v", err)
	}
}

func TestDeterministicBuild(t *testing.T) {
	a, err := BuildFragment(sampleSpec())
	if err != nil {
		t.Fatal(err)
	}
	b, err := BuildFragment(sampleSpec())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("same spec must produce byte-identical fragments")
	}
}

func TestMissingDigestRejected(t *testing.T) {
	// A bare ftyp has no moof/mdat/digest and must fail inspection cleanly.
	bare := []byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p'}
	bare = append(bare, make([]byte, 0x10)...)
	if _, err := Inspect(bytes.NewReader(bare)); !errors.Is(err, ErrNoDigest) {
		t.Fatalf("want ErrNoDigest, got %v", err)
	}
}
