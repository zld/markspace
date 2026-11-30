package pack

import (
	"os"
	"path/filepath"
	"testing"

	"relayctl/internal/fault"
)

func sampleRequest() Request {
	return Request{
		NodeKey:     "pack-a",
		TaskKey:     "task-1",
		Attempts:    2,
		InputDigest: "abc123",
		Segments: []Segment{
			{Source: "opening.mp4", StartByte: 100, EndByte: 200},
			{Source: "opening.mp4", StartByte: 0, EndByte: 50},
			{Source: "ending.mp4", StartByte: 10, EndByte: 90},
		},
		Payload: []byte("deterministic processing result"),
		Params:  map[string]string{"q": "high", "b": "2M"},
	}
}

func TestWriteDeterministicAndIdempotent(t *testing.T) {
	dir := t.TempDir()
	a, err := Write(dir, sampleRequest())
	if err != nil {
		t.Fatal(err)
	}
	b, err := Write(dir, sampleRequest())
	if err != nil {
		t.Fatal(err)
	}
	if a.SHA256 != b.SHA256 {
		t.Fatal("identical requests must produce identical checksums")
	}
	first, _ := os.ReadFile(a.Path)
	second, _ := os.ReadFile(b.Path)
	if string(first) != string(second) {
		t.Fatal("rewrite must be byte-identical (no duplicate output)")
	}
	// Segments must be canonicalized into source/offset order.
	want := []Segment{
		{Source: "ending.mp4", StartByte: 10, EndByte: 90},
		{Source: "opening.mp4", StartByte: 0, EndByte: 50},
		{Source: "opening.mp4", StartByte: 100, EndByte: 200},
	}
	for i, s := range a.Manifest.Segments {
		if s != want[i] {
			t.Fatalf("segment %d = %+v, want %+v", i, s, want[i])
		}
	}
}

func TestAttemptsMoveChecksum(t *testing.T) {
	dir := t.TempDir()
	req := sampleRequest()
	a, _ := Write(dir, req)
	req.Attempts = 3
	b, _ := Write(filepath.Join(dir, "other"), req)
	if a.SHA256 == b.SHA256 {
		t.Fatal("retry count is part of identity and must move the checksum")
	}
}

func TestVerifyRoundTrip(t *testing.T) {
	dir := t.TempDir()
	a, err := Write(dir, sampleRequest())
	if err != nil {
		t.Fatal(err)
	}
	m, err := Verify(a.Path, a.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	if m.NodeKey != "pack-a" || m.Attempts != 2 {
		t.Fatalf("manifest mismatch: %+v", m)
	}
	// Flip a byte: verification must fail with a checksum fault.
	raw, _ := os.ReadFile(a.Path)
	raw[len(raw)-1] ^= 0xFF
	corrupt := filepath.Join(dir, "corrupt.rlasset")
	if err := os.WriteFile(corrupt, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(corrupt, a.SHA256); !fault.Is(err, fault.CodeChecksum) {
		t.Fatalf("want CHECKSUM_FAILURE, got %v", err)
	}
}

func TestMarkUndeliverable(t *testing.T) {
	dir := t.TempDir()
	a, err := MarkUndeliverable(dir, sampleRequest())
	if err != nil {
		t.Fatal(err)
	}
	if !a.Manifest.Undeliverable {
		t.Fatal("partial result must be flagged undeliverable")
	}
}
