package fingerprint

import (
	"strings"
	"testing"

	"mediavault/internal/index"
)

func baseFormat() index.Format {
	return index.Format{SampleRate: 48000, Channels: 2, BitsPerSample: 16, FrameSize: 4}
}

func TestHashStableAndHexEncoded(t *testing.T) {
	payload := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	a, err := Hash(baseFormat(), payload)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Hash(baseFormat(), payload)
	if err != nil {
		t.Fatal(err)
	}
	if a.SHA256 != b.SHA256 {
		t.Fatal("identical input must produce identical digest")
	}
	if len(a.SHA256) != 64 || strings.ToLower(a.SHA256) != a.SHA256 {
		t.Fatalf("digest must be 64 lowercase hex chars, got %q", a.SHA256)
	}
	if _, err := Hash(baseFormat(), nil); err == nil || !strings.Contains(err.Error(), ErrEmptyBlock) {
		t.Fatalf("empty payload must fail with %s", ErrEmptyBlock)
	}
}

func TestFormatAndByteSensitivity(t *testing.T) {
	payload := []byte{9, 8, 7, 6}
	ref, err := Hash(baseFormat(), payload)
	if err != nil {
		t.Fatal(err)
	}

	// One payload byte changed -> different digest.
	changed := append([]byte(nil), payload...)
	changed[0] ^= 0xFF
	fp, _ := Hash(baseFormat(), changed)
	if fp.SHA256 == ref.SHA256 {
		t.Fatal("changed sample bytes must change the digest")
	}

	// Same bytes with a different format: the byte digest is the same
	// because identical sample bytes hash alike, but Equal must reject
	// them since the format metadata differs (no cross-format dedup).
	perturbations := []index.Format{
		{SampleRate: 44100, Channels: 2, BitsPerSample: 16, FrameSize: 4},
		{SampleRate: 48000, Channels: 1, BitsPerSample: 16, FrameSize: 2},
		{SampleRate: 48000, Channels: 2, BitsPerSample: 24, FrameSize: 6},
		{SampleRate: 48000, Channels: 2, BitsPerSample: 16, FrameSize: 8},
	}
	for i, pf := range perturbations {
		got, err := Hash(pf, payload)
		if err != nil {
			t.Fatal(err)
		}
		if Equal(got, ref) {
			t.Fatalf("perturbation %d must not compare equal across formats", i)
		}
	}

	if !Equal(ref, ref) {
		t.Fatal("fingerprint must equal itself")
	}
}

func TestCheckCompatibility(t *testing.T) {
	ref := baseFormat()
	if err := CheckCompatibility(ref, baseFormat()); err != nil {
		t.Fatalf("identical formats must be compatible: %v", err)
	}
	other := ref
	other.BitsPerSample = 24
	if err := CheckCompatibility(ref, other); err == nil || !strings.Contains(err.Error(), ErrFormatMismatch) {
		t.Fatalf("want %s, got %v", ErrFormatMismatch, err)
	}
}
