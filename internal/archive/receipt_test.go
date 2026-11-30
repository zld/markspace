package archive

import (
	"os"
	"testing"
)

func sampleManifest() *Manifest {
	return &Manifest{
		Version:     CurrentManifestVersion,
		SampleID:    "sample-rc",
		TotalFrames: 64,
		BlockFrames: 32,
		Format:      Format{SampleRate: 48000, Channels: 2, BitsPerSample: 16, FrameSize: 4},
		Blocks: []BlockEntry{
			{Index: 0, SHA256: "a0", StartSample: 0, EndSample: 32, Status: StatusCommitted, ArchiveLength: 128},
			{Index: 1, SHA256: "a1", StartSample: 32, EndSample: 64, Status: StatusCommitted, ArchiveLength: 128},
			{Index: 2, SHA256: "a2", StartSample: 64, EndSample: 96, Status: StatusCorrupt, FailureCode: ErrBlockCorrupt, FailureOffset: 7},
		},
	}
}

func TestReceiptRoundTripAndVerification(t *testing.T) {
	dir := t.TempDir()
	m := sampleManifest()
	if err := WriteManifest(dir, m); err != nil {
		t.Fatal(err)
	}
	if err := WriteReceipt(dir, m); err != nil {
		t.Fatal(err)
	}
	rc, off, err := ReadReceipt(dir)
	if err != nil {
		t.Fatal(err)
	}
	if off < 0 || rc.SampleID != m.SampleID || rc.ManifestSHA256 != m.ManifestSHA256 {
		t.Fatalf("receipt content wrong: %+v off=%d", rc, off)
	}
	if rc.TotalBlocks != 3 || rc.CommittedBlocks != 2 || rc.CorruptBlocks != 1 {
		t.Fatalf("receipt block counts wrong: %+v", rc)
	}
	if err := VerifyReceipt(dir, m); err != nil {
		t.Fatalf("matching receipt must verify: %v", err)
	}

	// A changed manifest must fail verification and report the offset.
	changed := sampleManifest()
	changed.SampleID = "sample-other"
	if err := WriteManifest(dir, changed); err != nil {
		t.Fatal(err)
	}
	err = VerifyReceipt(dir, changed)
	if err == nil {
		t.Fatal("digest mismatch must reject archive completeness")
	}
	be := err.(*BlockError)
	if be.Code != ErrReceiptDigest || be.Offset != off {
		t.Fatalf("want %s at offset %d, got %+v", ErrReceiptDigest, off, be)
	}
}

func TestReceiptMissingAndTampered(t *testing.T) {
	dir := t.TempDir()
	m := sampleManifest()
	if err := WriteManifest(dir, m); err != nil {
		t.Fatal(err)
	}
	// No receipt file at all -> refuse completeness with a stable code.
	if _, _, err := ReadReceipt(dir); err == nil || err.(*BlockError).Code != ErrReceiptMissing {
		t.Fatalf("want %s, got %v", ErrReceiptMissing, err)
	}
	if err := VerifyReceipt(dir, m); err == nil || err.(*BlockError).Code != ErrReceiptMissing {
		t.Fatalf("missing receipt must fail verification, got %v", err)
	}

	if err := WriteReceipt(dir, m); err != nil {
		t.Fatal(err)
	}
	// Truncate the uuid payload: the box header then overruns the
	// file, so the receipt cannot be trusted for a completeness claim.
	p := ReceiptPath(dir)
	raw, _ := os.ReadFile(p)
	if err := os.WriteFile(p, raw[:len(raw)-6], 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := ReadReceipt(dir)
	if err == nil {
		t.Fatal("truncated receipt must fail")
	}
	be := err.(*BlockError)
	if be.Code != ErrReceiptMissing && be.Code != ErrReceiptDigest {
		t.Fatalf("tampered receipt must fail a receipt code, got %+v", be)
	}
	if be.Offset < 0 {
		t.Fatal("receipt failure must carry the failing box offset")
	}
}
