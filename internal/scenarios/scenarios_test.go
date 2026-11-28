package scenarios

import (
	"path/filepath"
	"testing"

	"archivectl/internal/report"
)

func newRunner(t *testing.T) *Runner {
	t.Helper()
	now := int64(0)
	return New(Options{WorkDir: t.TempDir(), Now: func() int64 { now++; return now }})
}

func TestScenarioInvariants(t *testing.T) {
	r := newRunner(t)

	clean, err := r.runCase(CaseClean)
	if err != nil {
		t.Fatal(err)
	}
	if clean.ExitCode != 0 || !clean.SameDigest {
		t.Fatalf("clean: exit=%d same=%v", clean.ExitCode, clean.SameDigest)
	}

	replace, err := r.runCase(CaseReplace)
	if err != nil {
		t.Fatal(err)
	}
	if replace.CacheHit {
		t.Fatal("same-path replacement must not hit the content cache")
	}

	rewrap, err := r.runCase(CaseRewrap)
	if err != nil {
		t.Fatal(err)
	}
	if !rewrap.ContentHit || !rewrap.IndexRebuilt {
		t.Fatalf("rewrap: contentHit=%v indexRebuilt=%v", rewrap.ContentHit, rewrap.IndexRebuilt)
	}

	meta, err := r.runCase(CaseMetadata)
	if err != nil {
		t.Fatal(err)
	}
	if !meta.ContentHit || meta.IndexRebuilt {
		t.Fatalf("metadata: contentHit=%v indexRebuilt=%v", meta.ContentHit, meta.IndexRebuilt)
	}

	trunc, err := r.runCase(CaseTruncated)
	if err != nil {
		t.Fatal(err)
	}
	if trunc.ExitCode != 2 {
		t.Fatalf("truncated exit=%d", trunc.ExitCode)
	}
	if !hasCode(trunc.Manifest, "E_MP4_STRUCTURE") {
		t.Fatalf("truncated errors=%+v", trunc.Manifest.Errors)
	}
	if trunc.HalfBuilt != 0 {
		t.Fatalf("truncated half_built=%d", trunc.HalfBuilt)
	}

	cue, err := r.runCase(CaseCueRange)
	if err != nil {
		t.Fatal(err)
	}
	if cue.ExitCode != 2 || !hasCode(cue.Manifest, "E_CUE_OUT_OF_RANGE") {
		t.Fatalf("cue-range exit=%d errors=%+v", cue.ExitCode, cue.Manifest.Errors)
	}

	interrupt, err := r.runCase(CaseInterrupt)
	if err != nil {
		t.Fatal(err)
	}
	if interrupt.ExitCode != 0 {
		t.Fatalf("interrupt resume exit=%d", interrupt.ExitCode)
	}
	if interrupt.HalfBuilt != 0 {
		t.Fatalf("interrupt half_built=%d", interrupt.HalfBuilt)
	}

	rollback, err := r.runCase(CaseRollback)
	if err != nil {
		t.Fatal(err)
	}
	if !rollback.RollbackOK || rollback.RollbackFrom == "" || rollback.RollbackTo == "" {
		t.Fatalf("rollback=%+v", rollback)
	}

	mapping, err := r.runCase(CaseMapping)
	if err != nil {
		t.Fatal(err)
	}
	if mapping.Manifest.Unresolved != 0 || mapping.Manifest.ConflictCount == 0 || mapping.Manifest.MissingCount == 0 {
		t.Fatalf("mapping: unresolved=%d conflicts=%d missing=%d",
			mapping.Manifest.Unresolved, mapping.Manifest.ConflictCount, mapping.Manifest.MissingCount)
	}
}

func TestMetricsMeetTargets(t *testing.T) {
	r := newRunner(t)
	for _, name := range []string{CaseClean, CaseRewrap, CaseMetadata, CaseInterrupt} {
		res, err := r.runCase(name)
		if err != nil {
			t.Fatal(err)
		}
		m := res.Manifest.Metrics
		if abs(m.BitrateDeltaPct) > 5 {
			t.Errorf("%s bitrate delta %.3f exceeds 5%%", name, m.BitrateDeltaPct)
		}
		if m.PSNRDb < 35 {
			t.Errorf("%s psnr %.3f below 35", name, m.PSNRDb)
		}
		if m.AlignmentErrorMs > 20 {
			t.Errorf("%s alignment %.3f ms exceeds 20", name, m.AlignmentErrorMs)
		}
	}
}

func TestVerifyRoundTrip(t *testing.T) {
	r := newRunner(t)
	if _, err := r.Run(CaseAll); err != nil {
		t.Fatal(err)
	}
	results, err := r.Verify()
	if err != nil {
		t.Fatal(err)
	}
	if len(results) == 0 {
		t.Fatal("no verify results")
	}
	for _, vr := range results {
		if !vr.DigestMatch {
			t.Errorf("%s digest mismatch: recorded=%s recomputed=%s", vr.Case, vr.Recorded, vr.Recomputed)
		}
		if vr.HalfBuilt != 0 {
			t.Errorf("%s half_built=%d", vr.Case, vr.HalfBuilt)
		}
	}
	// Rollback evidence must be present and successful.
	var found bool
	for _, vr := range results {
		if vr.Case == CaseRollback {
			found = true
			if !vr.RollbackOK || vr.RollbackFrom == "" || vr.RollbackTo == "" {
				t.Fatalf("rollback verify=%+v", vr)
			}
		}
	}
	if !found {
		t.Fatal("rollback case missing from verify")
	}
}

func TestCaseDirsAreIsolated(t *testing.T) {
	r := newRunner(t)
	a, _ := r.caseDirs(CaseClean)
	b, _ := r.caseDirs(CaseReplace)
	if a == b || filepath.Dir(a) != filepath.Dir(b) {
		t.Fatalf("case dirs not isolated: %s %s", a, b)
	}
}

func hasCode(m report.Manifest, code string) bool {
	for _, e := range m.Errors {
		if e.Code == code {
			return true
		}
	}
	return false
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}
