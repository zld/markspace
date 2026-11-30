package scenario

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"mediasync/internal/mserr"
)

func TestDemoAcceptance(t *testing.T) {
	dir := t.TempDir()
	res, err := Demo(Options{Seed: 7, OutDir: dir})
	if err != nil {
		t.Fatalf("demo: %v", err)
	}
	if res.SyncErrorTic > 1 {
		t.Fatalf("sync_error_tic=%d exceeds 1", res.SyncErrorTic)
	}
	if res.LossRecoveryRate != 1.0 {
		t.Fatalf("loss_recovery_rate=%v want 1.0", res.LossRecoveryRate)
	}
	if len(res.Errors) != 0 {
		t.Fatalf("errors=%v", res.Errors)
	}
	if res.ManifestSHA256 == "" {
		t.Fatalf("empty manifest digest")
	}
	if res.Segments == 0 {
		t.Fatalf("no segments produced")
	}
	if res.RecoveredPackets != res.MissingPackets || res.MissingPackets == 0 {
		t.Fatalf("recovered=%d missing=%d", res.RecoveredPackets, res.MissingPackets)
	}
	// A manifest file must exist and match the reported digest.
	path := filepath.Join(dir, "align", "manifest.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	doc := digestBytes(data)
	if doc != res.ManifestSHA256 {
		t.Fatalf("manifest file digest %s != reported %s", doc, res.ManifestSHA256)
	}
}

// digestBytes returns the hex SHA-256 of data.
func digestBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestDemoResumeStable(t *testing.T) {
	dir := t.TempDir()
	first, err := Demo(Options{Seed: 7, OutDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	second, err := ResumeAlign(Options{Seed: 7, OutDir: AlignDir(dir)})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if first.ManifestSHA256 != second.ManifestSHA256 {
		t.Fatalf("digest changed on resume: %s vs %s", first.ManifestSHA256, second.ManifestSHA256)
	}
	if second.DuplicateSegments != 0 {
		t.Fatalf("duplicate segments on resume: %d", second.DuplicateSegments)
	}
}

func TestDemoJSONFields(t *testing.T) {
	res, err := Demo(Options{Seed: 7, OutDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		"sync_error_tic", "loss_recovery_rate", "p95_ms",
		"manifest_sha256", "recovered_packets", "errors",
	} {
		if _, ok := m[field]; !ok {
			t.Fatalf("missing JSON field %q", field)
		}
	}
}

func TestDemoDeterministicDigest(t *testing.T) {
	d1 := t.TempDir()
	d2 := t.TempDir()
	a, err := Demo(Options{Seed: 42, OutDir: d1})
	if err != nil {
		t.Fatal(err)
	}
	b, err := Demo(Options{Seed: 42, OutDir: d2})
	if err != nil {
		t.Fatal(err)
	}
	if a.ManifestSHA256 != b.ManifestSHA256 {
		t.Fatalf("digest depends on output directory: %s vs %s", a.ManifestSHA256, b.ManifestSHA256)
	}
}

func TestScenarioNormal(t *testing.T) {
	res, err := Run(KindNormal, Options{Seed: 3, OutDir: t.TempDir()})
	if err != nil {
		t.Fatalf("normal: %v", err)
	}
	if res.SyncErrorTic > 1 || res.Segments == 0 || res.Cues == 0 {
		t.Fatalf("res=%+v", res)
	}
}

func TestScenarioLossRecoversAll(t *testing.T) {
	res, err := Run(KindLoss, Options{Seed: 3, OutDir: t.TempDir()})
	if err != nil {
		t.Fatalf("loss: %v", err)
	}
	if res.LossRecoveryRate != 1.0 || res.RecoveredPackets != res.MissingPackets {
		t.Fatalf("res=%+v", res)
	}
}

func TestScenarioDrift(t *testing.T) {
	res, err := Run(KindDrift, Options{Seed: 3, OutDir: t.TempDir()})
	if err != nil {
		t.Fatalf("drift: %v", err)
	}
	if res.DriftTicks == 0 {
		t.Fatalf("drift correction not recorded")
	}
	if res.SyncErrorTic > 1 {
		t.Fatalf("sync error %d", res.SyncErrorTic)
	}
}

func TestScenarioFailures(t *testing.T) {
	cases := []struct {
		kind Kind
		code mserr.Code
	}{
		{KindCorrupt, mserr.TruncatedInput},
		{KindOverlap, mserr.Overlap},
		{KindNoKeyframe, mserr.NoCommonKeyframe},
	}
	for _, c := range cases {
		res, err := Run(c.kind, Options{Seed: 3, OutDir: t.TempDir()})
		if err == nil {
			t.Fatalf("%s: expected error", c.kind)
		}
		if !mserr.HasCode(err, c.code) {
			t.Fatalf("%s: expected code %s, got %v", c.kind, c.code, err)
		}
		if len(res.Errors) == 0 {
			t.Fatalf("%s: no diagnostics", c.kind)
		}
		if res.Segments != 0 {
			t.Fatalf("%s: failure produced %d segments", c.kind, res.Segments)
		}
	}
}

func TestScenarioFailuresLocateInput(t *testing.T) {
	// Corrupt must locate a byte offset; overlap must locate a line.
	res, err := Run(KindCorrupt, Options{Seed: 3, OutDir: t.TempDir()})
	if err == nil {
		t.Fatal("expected error")
	}
	e, ok := mserr.From(err)
	if !ok || !e.HasByte {
		t.Fatalf("corrupt error lacks byte offset: %v", err)
	}
	_ = res
	res, err = Run(KindOverlap, Options{Seed: 3, OutDir: t.TempDir()})
	if err == nil {
		t.Fatal("expected error")
	}
	e, ok = mserr.From(err)
	if !ok || !e.HasLine {
		t.Fatalf("overlap error lacks line: %v", err)
	}
	_ = res
}

func TestParseKind(t *testing.T) {
	if _, err := ParseKind("nope"); !mserr.HasCode(err, mserr.Unsupported) {
		t.Fatalf("expected Unsupported, got %v", err)
	}
	k, err := ParseKind("loss")
	if err != nil || k != KindLoss {
		t.Fatalf("k=%v err=%v", k, err)
	}
}
