package pipeline_test

import (
	"path/filepath"
	"testing"

	"mediarc/internal/media"
	"mediarc/internal/pipeline"
)

func TestRunDemoDeterministicAndZeroDeltas(t *testing.T) {
	dir1 := filepath.Join(t.TempDir(), "run1")
	res1, err := pipeline.RunDemo(pipeline.DemoConfig{OutDir: dir1, Seed: 17})
	if err != nil {
		t.Fatalf("demo run 1: %v", err)
	}
	dir2 := filepath.Join(t.TempDir(), "run2")
	res2, err := pipeline.RunDemo(pipeline.DemoConfig{OutDir: dir2, Seed: 17})
	if err != nil {
		t.Fatalf("demo run 2: %v", err)
	}

	// Fixed seed => identical manifest digests.
	if res1.Manifest.ManifestSHA == "" {
		res1.Manifest.Digest()
	}
	if res2.Manifest.ManifestSHA == "" {
		res2.Manifest.Digest()
	}
	if res1.Manifest.ManifestSHA != res2.Manifest.ManifestSHA {
		t.Fatalf("manifest not deterministic: %s != %s",
			res1.Manifest.ManifestSHA, res2.Manifest.ManifestSHA)
	}

	// Mapping count equals input sample count and all deltas are zero.
	if res1.Manifest.TotalSamples != 40 {
		t.Fatalf("mapped samples=%d want 40", res1.Manifest.TotalSamples)
	}
	if res1.Manifest.MaxTimeDeltaTicks != 0 || res1.Manifest.MaxByteDelta != 0 {
		t.Fatalf("expected zero deltas, got time=%d byte=%d",
			res1.Manifest.MaxTimeDeltaTicks, res1.Manifest.MaxByteDelta)
	}
	if len(res1.Manifest.Failures) != 0 {
		t.Fatalf("happy path must have no failures: %+v", res1.Manifest.Failures)
	}

	// RTP stream counters reflect duplicates and burst recovery.
	for _, s := range res1.Manifest.RTP {
		if s.Duplicates == 0 {
			t.Fatal("expected duplicate RTP packets to be counted")
		}
		if s.Recovered == 0 {
			t.Fatal("expected burst-loss recovery")
		}
	}
}

func TestRunVerifySurfacesEveryFaultStage(t *testing.T) {
	faults := []string{
		pipeline.FaultTruncatedBox,
		pipeline.FaultBadOffset,
		pipeline.FaultDuplicate,
		pipeline.FaultBurstLoss,
	}
	dir := filepath.Join(t.TempDir(), "verify")
	rep, err := pipeline.RunVerify(dir, 17, faults)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if len(rep.SilentFailures) != 0 {
		t.Fatalf("silent failures: %v", rep.SilentFailures)
	}

	stages := map[string]bool{}
	codes := map[string]bool{}
	for _, o := range rep.Outcomes {
		stages[o.Stage] = true
		codes[o.Code] = true
		if !o.Recovered && !o.Rejected {
			t.Fatalf("fault %s has no disposition", o.Name)
		}
	}
	// parse, transform and verify stages must all be covered.
	for _, want := range []string{
		media.StageParse, media.StageTransform, media.StageVerify,
	} {
		if !stages[want] {
			t.Fatalf("stage %s not covered; got %v", want, stages)
		}
	}
	// Expected codes are present.
	for _, want := range []string{
		media.CodeTruncatedBox, media.CodeBadOffset,
		media.CodeDuplicatePacket, media.CodeBurstLoss,
	} {
		if !codes[want] {
			t.Fatalf("code %s missing; got %v", want, codes)
		}
	}
}

func TestInjectedOffsetsAreReported(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "off")
	rep, err := pipeline.RunVerify(dir, 17, []string{
		pipeline.FaultTruncatedBox, pipeline.FaultBadOffset,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range rep.Outcomes {
		if o.Offset < 0 {
			t.Fatalf("fault %s reported no offset", o.Name)
		}
	}
	// The bad-offset fault must surface at the verify stage with the exact
	// injected sentinel offset.
	for _, o := range rep.Outcomes {
		if o.Name == pipeline.FaultBadOffset {
			if o.Stage != media.StageVerify || o.Code != media.CodeBadOffset ||
				o.Offset != pipeline.BadOffsetSentinel {
				t.Fatalf("bad-offset fault wrong: stage=%s code=%s offset=%d",
					o.Stage, o.Code, o.Offset)
			}
		}
	}
}
