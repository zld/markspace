package migrate

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"medialab/internal/manifest"
	"medialab/internal/verify"
)

func writeV1(t *testing.T, dir string) string {
	t.Helper()
	m := &manifest.Manifest{
		Version:      manifest.V1,
		ID:           "fixture",
		CreatedAt:    "2026-01-01T00:00:00Z",
		QualityFloor: 0.95,
		MaxBitrate:   12_000_000,
		BudgetMs:     300_000,
		Files: []manifest.MediaFile{{
			Path: "a.mp4", SizeBytes: 100, SHA256: "abcd", MovieTimescale: 1000,
			Tracks: []manifest.Track{{
				ID: 1, Kind: "audio", Codec: "mp4a", Timescale: 48000,
				ChannelCount: 2, SampleRate: 48000,
				Keyframes: []int{0, 4},
				EditList: []manifest.Edit{
					{SegmentDurationTicks: 100, MediaTimeTicks: -1},
					{SegmentDurationTicks: 900, MediaTimeTicks: 4800},
				},
				Segments: []manifest.Segment{{Name: "s0", MediaTimeTicks: 4800, DurationTicks: 960, SHA256: "aa"}},
			}},
		}},
	}
	path := filepath.Join(dir, "v1.json")
	if err := manifest.WriteFile(path, m); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunMigrates(t *testing.T) {
	dir := t.TempDir()
	src := writeV1(t, dir)
	before, _ := os.ReadFile(src)
	res, err := Run(Options{ManifestPath: src, To: manifest.V2})
	if err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if len(res.CompletedStages) != 3 {
		t.Fatalf("stages = %v", res.CompletedStages)
	}
	if res.RolledBack {
		t.Fatal("unexpected rollback")
	}
	out, err := manifest.Load(res.OutputPath)
	if err != nil {
		t.Fatal(err)
	}
	if out.Version != manifest.V2 {
		t.Fatalf("version = %s", out.Version)
	}
	after, _ := os.ReadFile(src)
	if !bytes.Equal(before, after) {
		t.Fatal("source manifest changed")
	}
}

func TestFailureAtValidateRestoresSource(t *testing.T) {
	dir := t.TempDir()
	src := writeV1(t, dir)
	before, _ := os.ReadFile(src)
	res, err := Run(Options{ManifestPath: src, To: manifest.V2, FailAt: StageValidate})
	if err == nil {
		t.Fatal("expected injected failure")
	}
	if !errors.Is(err, ErrInjectedFailure) {
		t.Fatalf("error = %v", err)
	}
	if res.RolledBack {
		// Validation runs before any mutation; there is nothing to restore
		// and the source must be byte-identical regardless.
		t.Log("rollback reported before mutation")
	}
	after, _ := os.ReadFile(src)
	if verify.HashBytes(after) != verify.HashBytes(before) {
		t.Fatal("source changed after validate failure")
	}
}

func TestFailureAtCommitRollsBack(t *testing.T) {
	dir := t.TempDir()
	src := writeV1(t, dir)
	before, _ := os.ReadFile(src)
	res, err := Run(Options{ManifestPath: src, To: manifest.V2, FailAt: StageCommit})
	if err == nil {
		t.Fatal("expected injected failure")
	}
	if !res.RolledBack || !res.RollbackHashMatch {
		t.Fatalf("rollback = %+v", res)
	}
	after, _ := os.ReadFile(src)
	if verify.HashBytes(after) != res.OriginalHash {
		t.Fatal("restored hash differs from original")
	}
	if !bytes.Equal(before, after) {
		t.Fatal("restored bytes differ from original")
	}
	if _, statErr := os.Stat(res.OutputPath); !os.IsNotExist(statErr) {
		t.Fatal("failed commit left an output file behind")
	}
}

func TestFailureAtStageCleansTempFiles(t *testing.T) {
	dir := t.TempDir()
	src := writeV1(t, dir)
	before, _ := os.ReadFile(src)
	if _, err := Run(Options{ManifestPath: src, To: manifest.V2, FailAt: StageStage}); err == nil {
		t.Fatal("expected injected failure")
	}
	after, _ := os.ReadFile(src)
	if verify.HashBytes(after) != verify.HashBytes(before) {
		t.Fatal("source changed after stage failure")
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}

func TestRepeatedRunsAreIdentical(t *testing.T) {
	dir := t.TempDir()
	src := writeV1(t, dir)
	var hashes []string
	for i := 0; i < 3; i++ {
		res, err := Run(Options{ManifestPath: src, To: manifest.V2})
		if err != nil {
			t.Fatal(err)
		}
		hashes = append(hashes, res.OutputHash)
	}
	for i := 1; i < len(hashes); i++ {
		if hashes[i] != hashes[0] {
			t.Fatalf("run %d output hash %s != %s", i, hashes[i], hashes[0])
		}
	}
}

func TestValidateRejectsBadKeyframes(t *testing.T) {
	m := &manifest.Manifest{Files: []manifest.MediaFile{{
		Path: "a.mp4",
		Tracks: []manifest.Track{{
			ID: 1, Timescale: 1000, Keyframes: []int{2, 1},
		}},
	}}}
	if err := Validate(m); err == nil {
		t.Fatal("expected keyframe ordering error")
	}
	m.Files[0].Tracks[0].Keyframes = []int{0}
	m.Files[0].Tracks[0].Timescale = 0
	if err := Validate(m); err == nil {
		t.Fatal("expected zero timescale error")
	}
}

func TestRestoreWithoutCleanup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.json")
	if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := Backup{Path: path, Bytes: []byte("original"), Hash: hashBytes([]byte("original"))}
	if err := os.WriteFile(path, []byte("mutated"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := Restore(b, nil)
	if err != nil || got != b.Hash {
		t.Fatalf("restore = %q, %v", got, err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "original" {
		t.Fatalf("file = %q", data)
	}
}

func TestCommitFailureInPlaceRestoresSource(t *testing.T) {
	dir := t.TempDir()
	src := writeV1(t, dir)
	before, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	beforeHash := verify.HashBytes(before)
	res, err := Run(Options{
		ManifestPath: src, OutputPath: src, To: manifest.V2, FailAt: StageCommit,
	})
	if err == nil {
		t.Fatal("expected injected failure")
	}
	if !res.RolledBack || !res.RollbackHashMatch {
		t.Fatalf("rollback = %+v", res)
	}
	after, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("source manifest was destroyed: %v", err)
	}
	if verify.HashBytes(after) != beforeHash {
		t.Fatal("in-place rollback did not restore the original bytes")
	}
}
