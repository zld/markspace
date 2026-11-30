package internal

import (
	"testing"

	"mediapack/internal/fixture"
)

// fakePacker records every materialization so tests can assert exactly which
// segments were redone and prove a rerun never double-counts finished work.
type fakePacker struct {
	calls []string
}

func (f *fakePacker) Pack(rep, inPath string, data []byte) (string, []byte, error) {
	f.calls = append(f.calls, inPath)
	return inPath, data, nil
}

func recoverSetup(t *testing.T, inject []fixture.FaultKind) (
	*SegmentIndex, *ScanResult, map[string]string, map[string][]byte, *fixture.Bundle) {

	t.Helper()
	b, inputs, _ := parseBundle(t, 7, inject)
	scan := NewScanner().Scan(inputs)
	ix := NewSegmentIndex()
	indexSegments(ix, scan, fixture.DefaultReps(), "v1")
	expected := map[string]string{}
	sources := map[string][]byte{}
	for _, s := range b.Segments {
		expected[s.Name] = s.Checksum
		sources[s.Name] = s.Data
	}
	return ix, scan, expected, sources, b
}

func TestRecoveryResumesOnlyUnfinishedSegments(t *testing.T) {
	ix, scan, expected, sources, _ := recoverSetup(t, nil)
	// Simulate an interrupt after the first two high-rep segments completed.
	applyInterrupt(ix, DemoConfig{InterruptRep: "high", InterruptAfter: 2}, scan)

	packer := &fakePacker{}
	report, faults := Recover(ix, scan, expected, sources, packer)
	if len(faults) != 0 {
		t.Fatalf("clean bundle produced faults: %v", faults)
	}
	if report.ReusedTotal != 2 {
		t.Errorf("reused = %d, want 2 pre-completed segments", report.ReusedTotal)
	}
	plan := report.Plans["high"]
	if plan.ResumeIndex != 2 {
		t.Errorf("resume index = %d, want 2", plan.ResumeIndex)
	}
	// The interrupt only completed high-rep segments, so the four remaining
	// high segments plus all six low segments are packed in this run.
	if len(packer.calls) != 10 {
		t.Errorf("packed %d segments, want 10: %v", len(packer.calls), packer.calls)
	}
	// The high representation must not repack its two pre-completed segments.
	for _, c := range packer.calls {
		if c == "high/seg00000.m4s" || c == "high/seg00001.m4s" {
			t.Errorf("interrupt-completed segment was repacked: %s", c)
		}
	}
}

func TestRecoveryIsIdempotentOnRerun(t *testing.T) {
	ix, scan, expected, sources, _ := recoverSetup(t, nil)
	applyInterrupt(ix, DemoConfig{InterruptRep: "high", InterruptAfter: 2}, scan)

	first := &fakePacker{}
	report1, f1 := Recover(ix, scan, expected, sources, first)
	if len(f1) != 0 {
		t.Fatalf(f1[0].Error())
	}
	// A second run against the same index must find everything completed and
	// materialize nothing again.
	second := &fakePacker{}
	report2, f2 := Recover(ix, scan, expected, sources, second)
	if len(f2) != 0 {
		t.Fatalf(f2[0].Error())
	}
	if len(second.calls) != 0 {
		t.Errorf("rerun repacked %d finished segments: %v", len(second.calls), second.calls)
	}
	if report2.ReusedTotal <= report1.ReusedTotal {
		t.Errorf("reused did not grow after completion: %d -> %d",
			report1.ReusedTotal, report2.ReusedTotal)
	}
}

func TestFaultedRepresentationDoesNotBlockOtherReps(t *testing.T) {
	kinds := []fixture.FaultKind{
		fixture.FaultGap, fixture.FaultTfdtBackstep,
		fixture.FaultTruncated, fixture.FaultChecksum,
	}
	ix, scan, expected, sources, b := recoverSetup(t, kinds)
	packer := &fakePacker{}
	report, faults := Recover(ix, scan, expected, sources, packer)

	seenCodes := map[ErrorCode]bool{}
	for _, f := range faults {
		seenCodes[f.Code] = true
	}
	for _, c := range []ErrorCode{
		ErrSequenceGap, ErrTfdtBackstep, ErrTruncatedBox, ErrChecksum,
	} {
		if !seenCodes[c] {
			t.Errorf("recovery lost fault %s", c)
		}
	}

	// Every fault fixture record must be locatable through a reported fault.
	faultFiles := map[string]bool{}
	for _, f := range faults {
		faultFiles[f.Representation+"\x00"+f.File] = true
	}
	for _, inf := range b.Faults {
		if !faultFiles[inf.Representation+"\x00"+inf.File] {
			t.Errorf("injected fault %s/%s absent from recovery report",
				inf.Representation, inf.File)
		}
	}

	// Only truncation and checksum failures block materialization. Gap and
	// backstep faults stay recorded, but structurally valid segments carrying
	// them (or sitting before a blocking fault) are still packed.
	blocking := map[string]bool{}
	for _, inf := range b.Faults {
		if inf.Kind == fixture.FaultTruncated || inf.Kind == fixture.FaultChecksum {
			blocking[inf.File] = true
		}
	}
	for _, call := range packer.calls {
		if blocking[call] {
			t.Errorf("packer materialized blocking segment %s", call)
		}
	}
	// The low representation packs the segments before its truncation point,
	// independently of the high representation's faults.
	lowOutputs := 0
	for path := range report.OutputSHA {
		if len(path) >= 3 && path[:3] == "low" {
			lowOutputs++
		}
	}
	if lowOutputs == 0 {
		t.Error("healthy low-rep segments were not materialized despite rep-local high-rep faults")
	}
	// The high representation is blocked at its checksum fault (index 4), so it
	// materializes only the four healthy segments before it.
	highPlan := report.Plans["high"]
	for _, idx := range highPlan.RedoneSegments {
		if idx >= 4 {
			t.Errorf("high rep packed segment at/after its blocking fault: %d", idx)
		}
	}
}

func TestRecoveryOutputChecksumsAreStable(t *testing.T) {
	ix, scan, expected, sources, _ := recoverSetup(t, nil)
	p1 := &fakePacker{}
	r1, _ := Recover(ix, scan, expected, sources, p1)

	// Rebuild an independent index/scan and compare output hashes for the same
	// relative paths: deterministic fixture bytes must hash identically.
	ix2, scan2, expected2, sources2, _ := recoverSetup(t, nil)
	p2 := &fakePacker{}
	r2, _ := Recover(ix2, scan2, expected2, sources2, p2)
	for path, sha := range r1.OutputSHA {
		if r2.OutputSHA[path] != sha {
			t.Errorf("output %s hash changed across runs: %s != %s",
				path, sha, r2.OutputSHA[path])
		}
	}
}

func TestBoundaryVerificationWithinTolerance(t *testing.T) {
	_, scan, _, _, _ := recoverSetup(t, nil)
	results, boundaryFaults := VerifyBoundaries(scan.Reps, map[string]bool{})
	if len(results) == 0 {
		t.Fatal("no boundary comparisons produced")
	}
	for _, br := range results {
		if br.DeltaTicks > BoundaryToleranceTicks {
			t.Errorf("boundary %d delta %d exceeds tolerance %d",
				br.TickIndex, br.DeltaTicks, BoundaryToleranceTicks)
		}
	}
	if len(boundaryFaults) != 0 {
		t.Errorf("clean bundle produced boundary faults: %d", len(boundaryFaults))
	}
}
