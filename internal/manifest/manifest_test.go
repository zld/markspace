package manifest

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sampleManifest() *Manifest {
	return &Manifest{
		Version:      V1,
		ID:           "m-1",
		CreatedAt:    "2026-01-02T03:04:05Z",
		QualityFloor: 0.95,
		MaxBitrate:   12_000_000,
		BudgetMs:     300_000,
		Files: []MediaFile{{
			Path: "a.mp4", SizeBytes: 1234, SHA256: "deadbeef",
			MovieTimescale: 1000,
			Tracks: []Track{{
				ID: 1, Kind: "audio", Codec: "mp4a", Timescale: 48000,
				ChannelCount: 2, SampleRate: 48000,
				Keyframes: []int{0, 3},
				EditList: []Edit{
					{SegmentDurationTicks: 250, MediaTimeTicks: -1},
					{SegmentDurationTicks: 750, MediaTimeTicks: 4800},
				},
				Segments: []Segment{{Name: "s0", StartProgramTicks: 250, MediaTimeTicks: 4800, DurationTicks: 1024, SHA256: "aa"}},
			}},
		}},
	}
}

func TestEncodeDecodeV1RoundTrip(t *testing.T) {
	m := sampleManifest()
	data, err := Encode(m)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	if back.Version != V1 || back.ID != m.ID || back.QualityFloor != 0.95 {
		t.Fatalf("decoded = %+v", back)
	}
	if len(back.Files) != 1 || len(back.Files[0].Tracks) != 1 {
		t.Fatalf("files = %+v", back.Files)
	}
	tr := back.Files[0].Tracks[0]
	if tr.ChannelCount != 2 || tr.SampleRate != 48000 {
		t.Errorf("track layout = %+v", tr)
	}
	if len(tr.EditList) != 2 || tr.EditList[0].MediaTimeTicks != -1 {
		t.Errorf("edit list lost the empty marker: %+v", tr.EditList)
	}
	if len(tr.Keyframes) != 2 || tr.Keyframes[1] != 3 {
		t.Errorf("keyframes = %+v", tr.Keyframes)
	}
}

func TestDecodeRejectsUnknownVersion(t *testing.T) {
	_, err := Decode([]byte(`{"version":"v9","files":[]}`))
	if err == nil || !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("want ErrUnsupportedVersion, got %v", err)
	}
	_, err = Decode([]byte(`{"files":[]}`))
	if err == nil || !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("missing version: %v", err)
	}
}

func TestDecodeStrictRejectsUnknownFields(t *testing.T) {
	_, err := Decode([]byte(`{"version":"v1","files":[],"surprise":true}`))
	if err == nil {
		t.Fatal("unknown top-level field must be rejected")
	}
}

func TestLoadRejectsEscapingPaths(t *testing.T) {
	dir := t.TempDir()
	cases := []string{"../outside.mp4", "/abs/outside.mp4", ""}
	for _, rel := range cases {
		m := sampleManifest()
		m.Files[0].Path = rel
		data, err := Encode(m)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "v1.json")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Errorf("path %q should be rejected", rel)
		}
	}
}

func TestV2DigestIsDeterministic(t *testing.T) {
	m := sampleManifest()
	v2, err := AdaptV1ToV2(m)
	if err != nil {
		t.Fatal(err)
	}
	first, err := Encode(v2)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		again, err := AdaptV1ToV2(m)
		if err != nil {
			t.Fatal(err)
		}
		data, err := Encode(again)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first, data) {
			t.Fatalf("run %d produced different bytes", i)
		}
	}
	d1, err := Digest(v2)
	if err != nil {
		t.Fatal(err)
	}
	d2, err := Digest(v2)
	if err != nil || d1 != d2 {
		t.Fatalf("digest unstable: %s vs %s (%v)", d1, d2, err)
	}
	if !strings.HasPrefix(d1, "sha256:") {
		t.Errorf("digest = %q", d1)
	}
}

func TestV2RoundTripPreservesEmptyEdits(t *testing.T) {
	v2, err := AdaptV1ToV2(sampleManifest())
	if err != nil {
		t.Fatal(err)
	}
	data, err := Encode(v2)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	edits := back.Files[0].Tracks[0].EditList
	if len(edits) != 2 || edits[0].MediaTimeTicks != -1 || edits[1].MediaTimeTicks != 4800 {
		t.Fatalf("edits = %+v", edits)
	}
	// The v2 document itself records the empty flag explicitly.
	if !bytes.Contains(data, []byte(`"empty": true`)) {
		t.Errorf("v2 must mark empty edits:\n%s", data)
	}
	// Layout moves into a nested object; the neutral form still exposes it.
	if back.Files[0].Tracks[0].ChannelCount != 2 {
		t.Errorf("nested layout lost: %+v", back.Files[0].Tracks[0])
	}
}

func TestAdapterRejectsWrongDirection(t *testing.T) {
	if _, err := NewAdapter(V2, V1); err == nil {
		t.Fatal("v2 -> v1 is not supported")
	}
	v1 := sampleManifest()
	if _, err := AdaptV1ToV2(v1); err != nil {
		t.Fatal(err)
	}
}

func TestCloneIsDeep(t *testing.T) {
	m := sampleManifest()
	c := Clone(m)
	c.Files[0].Tracks[0].Keyframes[0] = 99
	c.Files[0].Tracks[0].EditList[0].MediaTimeTicks = 5
	if m.Files[0].Tracks[0].Keyframes[0] != 0 || m.Files[0].Tracks[0].EditList[0].MediaTimeTicks != -1 {
		t.Fatal("Clone must not alias slices")
	}
}

func TestWriteFileAtomicLeavesValidFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "v1.json")
	if err := WriteFile(path, sampleManifest()); err != nil {
		t.Fatal(err)
	}
	m, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != V1 {
		t.Fatalf("version = %s", m.Version)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "v1.json" {
		t.Fatalf("temporary files left behind: %v", entries)
	}
}
