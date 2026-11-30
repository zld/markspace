package engine

import (
	"path/filepath"
	"testing"

	"tsregress/internal/fault"
	"tsregress/internal/fixture"
)

// buildCapture runs the generator once into a test-owned directory and
// returns the 480p capture. It is the only slow fixture in the suite.
func buildCapture(t *testing.T) *fixture.Capture {
	t.Helper()
	dir := t.TempDir()
	if _, err := fixture.Generate(fixture.Options{
		Dir: dir, DurationMS: 3200, Seed: 7, Inject: fixture.All(),
	}); err != nil {
		t.Fatalf("generate: %v", err)
	}
	cap, err := fixture.LoadCapture(filepath.Join(dir, "rtp", "480p.json"))
	if err != nil {
		t.Fatal(err)
	}
	return cap
}

func counts(evs []fault.Event) map[fault.Code]int {
	m := map[fault.Code]int{}
	for _, e := range evs {
		m[e.Code]++
	}
	return m
}

func TestRunDetectsEveryInjectedClass(t *testing.T) {
	cap := buildCapture(t)
	dir := filepath.Join(t.TempDir(), "idx")
	s, err := Run(Options{Capture: cap, Dir: dir, CheckpointEvery: 64})
	if err != nil {
		t.Fatal(err)
	}
	want := []fault.Code{
		fault.CodeRTPReordered, fault.CodeRTPDuplicate, fault.CodeRTPGap,
		fault.CodeCCGap, fault.CodePCRRegressive, fault.CodePSICRC,
		fault.CodePSIVersion, fault.CodeTSTruncated,
	}
	c := counts(s.Events)
	for _, code := range want {
		if c[code] == 0 {
			t.Errorf("injected class %s not detected; counts=%v", code, c)
		}
	}
	if s.RTPCommitted == 0 || s.TSPackets == 0 || s.Anomalies == 0 {
		t.Fatalf("empty summary: %+v", s)
	}
	if s.PSIVersions < 2 {
		t.Fatalf("psi versions = %d, want at least 2", s.PSIVersions)
	}
}

func TestResumeMatchesFullRerun(t *testing.T) {
	cap := buildCapture(t)
	dir := filepath.Join(t.TempDir(), "idx")
	full, err := Run(Options{Capture: cap, Dir: dir, CheckpointEvery: 64})
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := Run(Options{Capture: cap, Dir: dir, CheckpointEvery: 64, Resume: true})
	if err != nil {
		t.Fatal(err)
	}
	if !resumed.Resumed {
		t.Fatal("run was not resumed")
	}
	if resumed.Digest != full.Digest {
		t.Fatalf("digest mismatch: %s vs %s", full.Digest, resumed.Digest)
	}
	if resumed.Anomalies != full.Anomalies {
		t.Fatalf("anomaly count %d vs %d", resumed.Anomalies, full.Anomalies)
	}
}

func TestCorruptBlockRecomputedFromTrustedPrefix(t *testing.T) {
	cap := buildCapture(t)
	dir := filepath.Join(t.TempDir(), "idx")
	full, err := Run(Options{Capture: cap, Dir: dir, CheckpointEvery: 64})
	if err != nil {
		t.Fatal(err)
	}
	// Damage one block and resume: everything from it onward is recomputed.
	damaged, err := Run(Options{Capture: cap, Dir: dir, CheckpointEvery: 64,
		Resume: true, InjectCorruption: true})
	if err != nil {
		t.Fatal(err)
	}
	if damaged.Digest != full.Digest {
		t.Fatalf("damaged pass digest differs: %s vs %s", damaged.Digest, full.Digest)
	}
	// The next pass must observe the damage and recover a prefix plus a
	// recomputed suffix, not blindly reuse the whole checkpoint.
	recovered, err := Run(Options{Capture: cap, Dir: dir, CheckpointEvery: 64, Resume: true})
	if err != nil {
		t.Fatal(err)
	}
	if !recovered.Resumed {
		t.Fatal("second resume did not report resumption")
	}
	if recovered.BlocksRecomputed == 0 {
		t.Fatalf("no recomputation reported after corruption: %+v", recovered)
	}
	if recovered.BlocksTrusted == 0 {
		t.Fatalf("no trusted prefix kept: %+v", recovered)
	}
	if recovered.Digest != full.Digest {
		t.Fatalf("recovered digest differs: %s vs %s", recovered.Digest, full.Digest)
	}
	if recovered.BlocksTotal != full.BlocksTotal {
		t.Fatalf("block count changed: %d vs %d", recovered.BlocksTotal, full.BlocksTotal)
	}
}

func TestForeignInputRejectedAtResume(t *testing.T) {
	cap := buildCapture(t)
	dir := filepath.Join(t.TempDir(), "idx")
	if _, err := Run(Options{Capture: cap, Dir: dir, CheckpointEvery: 64}); err != nil {
		t.Fatal(err)
	}
	// A different capture bound to the same directory must not reuse the
	// index; the run falls back to a full pass and says why.
	other := *cap
	other.Packets = append([]fixture.RTPPacket(nil), cap.Packets...)
	other.Packets[10].Seq++
	s, err := Run(Options{Capture: &other, Dir: dir, CheckpointEvery: 64, Resume: true})
	if err != nil {
		t.Fatal(err)
	}
	if !s.IndexCorrupt && s.Resumed {
		t.Fatalf("foreign index was trusted: %+v", s)
	}
}

func TestDeterministicRepeat(t *testing.T) {
	cap := buildCapture(t)
	a, err := Run(Options{Capture: cap, Dir: filepath.Join(t.TempDir(), "a"), CheckpointEvery: 32})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Run(Options{Capture: cap, Dir: filepath.Join(t.TempDir(), "b"), CheckpointEvery: 32})
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest != b.Digest {
		t.Fatalf("repeat run not deterministic: %s vs %s", a.Digest, b.Digest)
	}
}

func TestCleanCaptureHasNoDamageEvents(t *testing.T) {
	dir := t.TempDir()
	if _, err := fixture.Generate(fixture.Options{Dir: dir, DurationMS: 3200, Seed: 3}); err != nil {
		t.Fatal(err)
	}
	cap, err := fixture.LoadCapture(filepath.Join(dir, "rtp", "240p.json"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := Run(Options{Capture: cap, Dir: filepath.Join(t.TempDir(), "idx"), CheckpointEvery: 64})
	if err != nil {
		t.Fatal(err)
	}
	c := counts(s.Events)
	for _, code := range []fault.Code{
		fault.CodeRTPGap, fault.CodeRTPDuplicate, fault.CodeCCGap,
		fault.CodePCRWrap, fault.CodePSICRC, fault.CodeTSTruncated,
	} {
		if c[code] != 0 {
			t.Errorf("clean capture produced %s (%d)", code, c[code])
		}
	}
}

func TestResumeMatchesIndependentFullRun(t *testing.T) {
	cap := buildCapture(t)
	// The full run writes to its own directory; the resumed run must reach
	// the same digest from a checkpoint written elsewhere and then fed to
	// it, so neither shares incidental state.
	fullDir := filepath.Join(t.TempDir(), "full")
	full, err := Run(Options{Capture: cap, Dir: fullDir, CheckpointEvery: 128})
	if err != nil {
		t.Fatal(err)
	}
	resumeDir := filepath.Join(t.TempDir(), "resume")
	if _, err := Run(Options{Capture: cap, Dir: resumeDir, CheckpointEvery: 128}); err != nil {
		t.Fatal(err)
	}
	resumed, err := Run(Options{Capture: cap, Dir: resumeDir, CheckpointEvery: 128, Resume: true})
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Digest != full.Digest {
		t.Fatalf("independent digest mismatch: %s vs %s", full.Digest, resumed.Digest)
	}
	if resumed.BytesRead != 0 {
		t.Fatalf("full-cover resume read %d bytes", resumed.BytesRead)
	}
}
