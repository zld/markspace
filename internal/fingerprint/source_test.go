package fingerprint

import (
	"bytes"
	"testing"

	"continuity/internal/fault"
	"continuity/internal/testmp4"
)

func fixture(t *testing.T, meta []byte) []byte {
	t.Helper()
	b := testmp4.New()
	if err := b.AddTrack(testmp4.TrackSpec{
		Timescale: 1000, Handler: "vide",
		Deltas: []uint32{100, 100, 100}, Sizes: []uint32{40, 40, 40},
	}); err != nil {
		t.Fatal(err)
	}
	if meta != nil {
		b.SetFreeformMetadata(meta)
	}
	raw, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func mustFP(t *testing.T, raw []byte, name string) *Fingerprint {
	t.Helper()
	fp, err := OfReader(bytes.NewReader(raw), int64(len(raw)), name)
	if err != nil {
		t.Fatalf("fingerprint %s: %v", name, err)
	}
	return fp
}

func TestDeterministicAndPartitioned(t *testing.T) {
	raw := fixture(t, []byte("title-one"))
	a, err := OfReader(bytes.NewReader(raw), int64(len(raw)), "mem://a.mp4")
	if err != nil {
		t.Fatal(err)
	}
	b, err := OfReader(bytes.NewReader(raw), int64(len(raw)), "mem://a.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if !a.Equal(*b) {
		t.Fatal("repeated fingerprinting must be identical")
	}
	if a.ContentHash == "" || a.ContainerHash == "" || a.MetadataHash == "" {
		t.Fatal("all partitions must be populated")
	}
	if a.WholeHash == a.ContentHash {
		t.Fatal("whole and content hashes must differ for a boxed file")
	}
}

func TestMetadataChangePreservesContent(t *testing.T) {
	one := fixture(t, []byte("title-one"))
	two := fixture(t, []byte("title-two-different"))
	fp1 := mustFP(t, one, "mem://a.mp4")
	fp2 := mustFP(t, two, "mem://a.mp4")

	if fp1.ContentHash != fp2.ContentHash {
		t.Fatal("mdat payload unchanged: content hash must match")
	}
	if fp1.MetadataHash == fp2.MetadataHash {
		t.Fatal("metadata edit must change metadata hash")
	}
	if fp1.ContainerHash == fp2.ContainerHash {
		t.Fatal("metadata box is part of container bytes: hash must change")
	}
	if fp1.WholeHash == fp2.WholeHash {
		t.Fatal("whole hash must change on any byte edit")
	}
}

func TestContainerChangeDetected(t *testing.T) {
	raw := fixture(t, nil)
	// Flip a byte inside ftyp (brand) without touching mdat payload.
	edited := append([]byte(nil), raw...)
	ftypBrand := bytes.Index(edited, []byte("isom"))
	edited[ftypBrand] = 'q'
	fp1 := mustFP(t, raw, "mem://a.mp4")
	fp2, err := OfReader(bytes.NewReader(edited), int64(len(edited)), "mem://a.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if fp1.ContentHash != fp2.ContentHash {
		t.Fatal("ftyp edit must not change content hash")
	}
	if fp1.ContainerHash == fp2.ContainerHash {
		t.Fatal("ftyp edit must change container hash")
	}
}

func TestContentChangeDetected(t *testing.T) {
	raw := fixture(t, nil)
	edited := append([]byte(nil), raw...)
	// Locate mdat payload start (after the 8-byte mdat header) and flip.
	mdatAt := bytes.Index(edited, []byte("mdat"))
	edited[mdatAt+8] ^= 0xFF
	fp1 := mustFP(t, raw, "mem://a.mp4")
	fp2, err := OfReader(bytes.NewReader(edited), int64(len(edited)), "mem://a.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if fp1.ContentHash == fp2.ContentHash {
		t.Fatal("mdat byte flip must change content hash")
	}
	if fp1.WholeHash == fp2.WholeHash {
		t.Fatal("whole hash must change with content")
	}
}

func TestSamePathReplacementDetected(t *testing.T) {
	raw := fixture(t, nil)
	edited := append([]byte(nil), raw...)
	mdatAt := bytes.Index(edited, []byte("mdat"))
	edited[mdatAt+8] ^= 0x01
	fp1 := mustFP(t, raw, "mem://same.mp4")
	fp2 := mustFP(t, edited, "mem://same.mp4")
	if fp1.Equal(*fp2) {
		t.Fatal("replacement at same path must yield a different fingerprint")
	}
}

func TestTruncationIsLocatedError(t *testing.T) {
	raw := fixture(t, nil)
	cut := len(raw) - 12
	_, err := OfReader(bytes.NewReader(raw[:cut]), int64(len(raw)), "mem://cut.mp4")
	if err == nil {
		t.Fatal("truncated stream must error")
	}
	if fault.CodeOf(err) != fault.CodeTruncated {
		t.Fatalf("want truncated_sample, got %v", err)
	}
}

func TestBadBoxRejected(t *testing.T) {
	// Declare a box smaller than its header.
	bad := make([]byte, 16)
	bad[0] = 0
	bad[1] = 0
	bad[2] = 0
	bad[3] = 4 // size 4 < 8
	copy(bad[4:8], "ftyp")
	_, err := OfReader(bytes.NewReader(bad), int64(len(bad)), "mem://bad.mp4")
	if fault.CodeOf(err) != fault.CodeBadContainer {
		t.Fatalf("want bad_container, got %v", err)
	}
}
