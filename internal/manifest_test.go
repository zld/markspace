package internal

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiskPackerWritesUnderRootOnly(t *testing.T) {
	root := t.TempDir()
	packer := &DiskPacker{Root: root}
	data := []byte("segment-bytes")
	outPath, out, err := packer.Pack("low", "low/seg00001.m4s", data)
	if err != nil {
		t.Fatal(err)
	}
	if outPath != "low/seg00001.m4s" {
		t.Errorf("returned path = %q", outPath)
	}
	written, err := os.ReadFile(filepath.Join(root, "low", "seg00001.m4s"))
	if err != nil {
		t.Fatal(err)
	}
	if string(written) != string(data) || string(out) != string(data) {
		t.Error("materialized bytes differ from input")
	}
	// No temp file may be left behind after a successful atomic rename.
	if _, err := os.Stat(filepath.Join(root, "low", "seg00001.m4s.tmp")); !os.IsNotExist(err) {
		t.Error("temporary output file was not removed")
	}
}

func TestManifestEncodeDecodeRoundTrip(t *testing.T) {
	original := &Manifest{
		SchemaVersion:    ErrorModelVersion,
		GroupFingerprint: "group-fp",
		GeneratedAt:      "seed-7",
		Entries: []ManifestEntry{
			{
				Code: ErrTfdtBackstep, File: "high/seg4.m4s",
				Representation: "high", Offset: 24,
				Interval: Interval{From: 24, To: 25},
				Detail:   "tfdt regressed", InputFP: "abc",
				RecoveryState: "recovered",
			},
		},
		Resume: map[string]ResumeState{
			"high": {ResumeIndex: 4, ReusedSegments: 2, RedoneSegments: []int{2, 3}},
		},
	}
	raw, hash, err := original.Render()
	if err != nil {
		t.Fatal(err)
	}
	if len(hash) != FingerprintSize {
		t.Errorf("manifest hash length = %d, want %d", len(hash), FingerprintSize)
	}
	decoded, err := DecodeManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.SchemaVersion != ErrorModelVersion {
		t.Errorf("schema = %q, want %q", decoded.SchemaVersion, ErrorModelVersion)
	}
	if len(decoded.Entries) != 1 || decoded.Entries[0].Code != ErrTfdtBackstep {
		t.Errorf("entries did not round-trip: %+v", decoded.Entries)
	}
	// Re-rendering the decoded manifest must reproduce the identical hash.
	_, hash2, err := decoded.Render()
	if err != nil {
		t.Fatal(err)
	}
	if hash != hash2 {
		t.Error("manifest hash changed after decode round-trip")
	}
}

func TestManifestStableAcrossEquivalentBuilds(t *testing.T) {
	faults := []*TraceError{
		NewTraceError(ErrSequenceGap, "second", WithRep("low"), WithFile("b.m4s"), WithOffset(9)),
		NewTraceError(ErrTruncatedBox, "first", WithRep("high"), WithFile("a.m4s"), WithOffset(3)),
	}
	fp := map[string]string{"a.m4s": "fp-a", "b.m4s": "fp-b"}
	m1 := BuildManifest("g", "stamp", faults, fp, nil)
	m2 := BuildManifest("g", "stamp", faults, fp, nil)
	r1, h1, _ := m1.Render()
	r2, h2, _ := m2.Render()
	if h1 != h2 || string(r1) != string(r2) {
		t.Error("equivalent manifests rendered differently")
	}
	// Canonical ordering: high/a before low/b.
	if m1.Entries[0].Representation != "high" {
		t.Errorf("manifest entries not sorted: %+v", m1.Entries)
	}
}
