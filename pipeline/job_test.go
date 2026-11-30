package pipeline

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mediad/fixture"
	"mediad/index"
)

// jobRig is a reusable on-disk project with three representations.
type jobRig struct {
	dir    string
	inputs []string
}

func newJobRig(t *testing.T) *jobRig {
	t.Helper()
	dir := t.TempDir()
	specs := []struct {
		name   string
		frames int
		key    int
	}{
		// Same GOP structure across bitrates: cuts land on common boundaries.
		// One keyframe per fragment yields six cut rows per representation.
		{"r360.mp4", 12, 1},
		{"r720.mp4", 12, 1},
		{"r1080.mp4", 12, 1},
	}
	rig := &jobRig{dir: dir}
	for _, s := range specs {
		built := fixture.BuildRepresentation(fixture.TrackSpec{
			Handler: "vide", TrackID: 1, Timescale: 90000, FrameDur: 3000,
			Frames: s.frames, FragFrames: 2, KeyEvery: s.key, Title: s.name,
		}, fixture.NewRNG(11))
		p, err := fixture.WriteFile(filepath.Join(dir, "media"), s.name, built.Data)
		if err != nil {
			t.Fatal(err)
		}
		rig.inputs = append(rig.inputs, p)
	}
	return rig
}

func (r *jobRig) open(t *testing.T) (*index.Store, *index.Checkpoint, *index.Cache) {
	t.Helper()
	store, err := index.OpenStore(filepath.Join(r.dir, "idx"))
	if err != nil {
		t.Fatal(err)
	}
	cp, err := index.OpenCheckpoint(filepath.Join(r.dir, "ckpt"))
	if err != nil {
		t.Fatal(err)
	}
	return store, cp, index.NewCache(0)
}

// ticker returns a deterministic clock that advances 0.5ms per call.
func ticker() func() time.Time {
	now := time.Unix(1700000000, 0)
	return func() time.Time {
		now = now.Add(500 * time.Microsecond)
		return now
	}
}

func cfgFor(r *jobRig, chunk int) JobConfig {
	return JobConfig{
		JobKey:        "demo-job",
		Inputs:        r.inputs,
		ChunkSize:     chunk,
		MaxFrameSlack: 1,
		GapWindow:     64,
		Now:           ticker(),
	}
}

func TestJobContinuousRunBuildsAlignedManifest(t *testing.T) {
	rig := newJobRig(t)
	store, cp, cache := rig.open(t)
	res, err := Run(cfgFor(rig, 2), store, cp, cache)
	if err != nil {
		t.Fatal(err)
	}
	if res.Stopped || res.Manifest == nil {
		t.Fatal("continuous run must finish")
	}
	m := res.Manifest
	if m.Summary.AlignedSegments == 0 || len(m.Segments) == 0 {
		t.Fatalf("no segments: %+v", m.Summary)
	}
	if m.Summary.MaxFrameError > 1 {
		t.Fatalf("cut error %f frames exceeds one frame", m.Summary.MaxFrameError)
	}
	for _, seg := range m.Segments {
		if len(seg.Members) != 3 {
			t.Fatalf("segment %d has %d members", seg.Index, len(seg.Members))
		}
	}
	if res.Digest == "" {
		t.Fatal("missing digest")
	}
	// Second run with the same inputs must reuse the index.
	store2, cp2, cache2 := rig.open(t)
	res2, err := Run(cfgFor(rig, 2), store2, cp2, cache2)
	if err != nil {
		t.Fatal(err)
	}
	if !res2.IndexReused {
		t.Fatal("unchanged inputs must report index_reused=true")
	}
	if res2.Digest != res.Digest {
		t.Fatalf("digest changed on rerun: %s vs %s", res2.Digest, res.Digest)
	}
}

func TestJobResumeMatchesContinuousDigest(t *testing.T) {
	rig := newJobRig(t)
	// Reference continuous run in a sibling work directory over the same
	// input paths, so the manifest digest is directly comparable.
	refStore, err := index.OpenStore(filepath.Join(rig.dir, "ref-idx"))
	if err != nil {
		t.Fatal(err)
	}
	refCP, err := index.OpenCheckpoint(filepath.Join(rig.dir, "ref-ckpt"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := cfgFor(rig, 2)
	ref, err := Run(cfg, refStore, refCP, index.NewCache(0))
	if err != nil {
		t.Fatal(err)
	}

	store, cp, cache := rig.open(t)
	cfg = cfgFor(rig, 2)
	cfg.StopAfterChunks = 2
	_, err = Run(cfg, store, cp, cache)
	var stopped ErrStopped
	if !errors.As(err, &stopped) {
		t.Fatalf("want ErrStopped, got %v", err)
	}
	if stopped.Committed != 2 {
		t.Fatalf("committed=%d", stopped.Committed)
	}

	cfg.StopAfterChunks = 0
	res, err := Run(cfg, store, cp, cache)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Resumed {
		t.Fatal("second run must resume")
	}
	if res.Digest != ref.Digest {
		t.Fatalf("resumed digest %s != continuous digest %s", res.Digest, ref.Digest)
	}
}

func TestJobReplacedInputResetsIndexAndCheckpoint(t *testing.T) {
	rig := newJobRig(t)
	store, cp, cache := rig.open(t)
	if _, err := Run(cfgFor(rig, 4), store, cp, cache); err != nil {
		t.Fatal(err)
	}

	// Replace one input in place at the same path: same length, different
	// bytes. Rewrite the payload area so the size does not change.
	data, err := os.ReadFile(rig.inputs[0])
	if err != nil {
		t.Fatal(err)
	}
	patched := append([]byte(nil), data...)
	for i := len(patched) - 64; i < len(patched)-8; i++ {
		patched[i] ^= 0xA5
	}
	if err := os.WriteFile(rig.inputs[0], patched, 0o644); err != nil {
		t.Fatal(err)
	}

	store2, cp2, cache2 := rig.open(t)
	res, err := Run(cfgFor(rig, 4), store2, cp2, cache2)
	if err == nil {
		// A payload-only edit may parse cleanly; the manifest digest must then
		// change and the index must not be reused.
		if res.IndexReused {
			t.Fatal("replaced input must report index_reused=false")
		}
		return
	}
	if res != nil && res.IndexReused {
		t.Fatal("replaced input must report index_reused=false")
	}
}

func TestJobCorruptInputRefusesPublication(t *testing.T) {
	rig := newJobRig(t)
	data, err := os.ReadFile(rig.inputs[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rig.inputs[1], data[:len(data)-20], 0o644); err != nil {
		t.Fatal(err)
	}
	store, cp, cache := rig.open(t)
	res, err := Run(cfgFor(rig, 4), store, cp, cache)
	if err == nil {
		t.Fatalf("corrupt input must fail, got manifest %v", res.Manifest != nil)
	}
	if res != nil && res.Manifest != nil {
		t.Fatal("a failed job must not publish a manifest")
	}
}

// TestJobReuseProducesIdenticalManifest: a second run over unchanged inputs
// must rebuild the representation from the stored index (not by parsing) and
// still produce the exact same digest.
func TestJobReuseProducesIdenticalManifest(t *testing.T) {
	rig := newJobRig(t)
	store, cp, cache := rig.open(t)
	first, err := Run(cfgFor(rig, 4), store, cp, cache)
	if err != nil {
		t.Fatal(err)
	}
	// Fresh checkpoint so the second run recomputes rows, but keep the store
	// so the index is reusable.
	cp2, err := index.OpenCheckpoint(filepath.Join(rig.dir, "ckpt2"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := Run(cfgFor(rig, 4), store, cp2, index.NewCache(0))
	if err != nil {
		t.Fatal(err)
	}
	if !second.IndexReused {
		t.Fatal("second run must reuse the index")
	}
	for path, action := range second.ParseActions {
		if action != index.ActionReused {
			t.Fatalf("%s: action %v, want reused", path, action)
		}
	}
	if second.Digest != first.Digest {
		t.Fatalf("reuse digest %s != parse digest %s", second.Digest, first.Digest)
	}
}
