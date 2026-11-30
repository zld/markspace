package main

import (
	"os"
	"path/filepath"
	"testing"

	"mediapack/internal/manifest"
	"mediapack/internal/recovery"
)

func TestInterruptResumeVerify(t *testing.T) {
	dir := t.TempDir()
	if code := runPipeline(Config{Dir: dir, Seed: 17, InterruptAfter: 2}); code != 0 {
		t.Fatalf("demo exit = %d", code)
	}
	st, err := recovery.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Stage != recovery.StageComposed {
		t.Fatalf("stage after interrupt = %s", st.Stage)
	}
	for _, layer := range defaultLayers {
		if cp := st.Layer(layer.Name); cp.LastSegment < 0 {
			t.Fatalf("layer %s made no progress: %+v", layer.Name, cp)
		}
	}
	if code := resumePipeline(dir); code != 0 {
		t.Fatalf("resume exit = %d", code)
	}
	if code := verifyPipeline(dir, 2); code != 0 {
		t.Fatalf("verify exit = %d", code)
	}
	st, _ = recovery.Load(dir)
	if st.Stage != recovery.StageVerified {
		t.Fatalf("final stage = %s", st.Stage)
	}
	m, err := manifest.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Frames) == 0 {
		t.Fatalf("no frames exported")
	}
	if m.MaxAlignErr.Permille() >= 1000 {
		t.Fatalf("alignment error >= 1 tick")
	}
	// Re-running the demo over the verified directory must be a no-op
	// with an identical manifest digest.
	if code := runPipeline(Config{Dir: dir, Seed: 17}); code != 0 {
		t.Fatalf("re-run exit = %d", code)
	}
	m2, err := manifest.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m2.Digest != m.Digest {
		t.Fatalf("re-run changed manifest digest")
	}
}

func TestDeterministicManifest(t *testing.T) {
	d1, d2 := t.TempDir(), t.TempDir()
	if code := runPipeline(Config{Dir: d1, Seed: 17, InterruptAfter: 3}); code != 0 {
		t.Fatalf("interrupted run: %d", code)
	}
	if code := resumePipeline(d1); code != 0 {
		t.Fatalf("resume: %d", code)
	}
	if code := runPipeline(Config{Dir: d2, Seed: 17}); code != 0 {
		t.Fatalf("uninterrupted run: %d", code)
	}
	m1, err := manifest.Read(d1)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := manifest.Read(d2)
	if err != nil {
		t.Fatal(err)
	}
	if m1.Digest != m2.Digest {
		t.Fatalf("manifest digests differ:\n%s\n%s", m1.Digest, m2.Digest)
	}
	for i := range m1.Frames {
		if m1.Frames[i].SHA256 != m2.Frames[i].SHA256 {
			t.Fatalf("frame %d hash differs across runs", i)
		}
	}
}

func TestCorruptInputKeepsArtifacts(t *testing.T) {
	dir := t.TempDir()
	if code := runPipeline(Config{Dir: dir, Seed: 1, Corrupt: "mxf-klv-length"}); code != 2 {
		t.Fatalf("corrupt exit = %d, want 2", code)
	}
	for _, artifact := range []string{"manifest.json", "export.json", "composed.json"} {
		if _, err := os.Stat(filepath.Join(dir, artifact)); !os.IsNotExist(err) {
			t.Fatalf("corrupt run wrote %s", artifact)
		}
	}
}

func TestVerifyFailureExit3(t *testing.T) {
	dir := t.TempDir()
	if code := runPipeline(Config{Dir: dir, Seed: 5}); code != 0 {
		t.Fatalf("demo: %d", code)
	}
	frame := filepath.Join(dir, "frames", "f-000000.rgba")
	if err := os.WriteFile(frame, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := verifyPipeline(dir, 1); code != 3 {
		t.Fatalf("verify exit = %d, want 3", code)
	}
}
