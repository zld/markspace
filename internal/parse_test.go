package internal

import (
	"testing"

	"mediapack/internal/fixture"
)

// parseAll is the test helper used by every parse test: generate one clean
// bundle and return the scanner inputs plus per-rep timescale.
func parseBundle(t *testing.T, seed int64, inject []fixture.FaultKind) (
	*fixture.Bundle, []SegmentInput, map[string]uint32) {

	t.Helper()
	b := fixture.Generate(seed, 120, fixture.DefaultReps(), inject)
	scales := map[string]uint32{}
	for _, in := range b.Inits {
		scales[in.Rep.Name] = in.Rep.Timescale
	}
	inputs := make([]SegmentInput, 0, len(b.Segments))
	for _, s := range b.Segments {
		inputs = append(inputs, SegmentInput{
			Rep: s.Rep.Name, File: s.Name, Index: s.Index,
			Data: s.Data, Timescale: scales[s.Rep.Name],
			ExpectedPayloadFP: s.Checksum,
		})
	}
	return b, inputs, scales
}

func TestParseInitSegment(t *testing.T) {
	b := fixture.Generate(1, 120, fixture.DefaultReps(), nil)
	for _, init := range b.Inits {
		pf, err := ParseFile(init.Name, init.Data)
		if err != nil {
			t.Fatalf("%s: %v", init.Name, err)
		}
		if pf.Init == nil {
			t.Fatalf("%s: init metadata missing", init.Name)
		}
		if pf.Init.Timescale != init.Rep.Timescale {
			t.Errorf("%s: timescale = %d, want %d", init.Name,
				pf.Init.Timescale, init.Rep.Timescale)
		}
		if pf.Init.TrackID != init.Rep.TrackID {
			t.Errorf("%s: track id = %d, want %d", init.Name,
				pf.Init.TrackID, init.Rep.TrackID)
		}
	}
}

func TestParseMediaSegmentFields(t *testing.T) {
	b, inputs, _ := parseBundle(t, 3, nil)
	want := map[string]fixture.SegmentFile{}
	for _, s := range b.Segments {
		want[s.Name] = s
	}
	for _, in := range inputs {
		pf, err := ParseFile(in.File, in.Data)
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", in.File, err)
		}
		if pf.Segment == nil {
			t.Fatalf("%s: segment metadata missing", in.File)
		}
		w := want[in.File]
		if pf.Segment.Sequence != w.Sequence {
			t.Errorf("%s: sequence = %d, want %d", in.File,
				pf.Segment.Sequence, w.Sequence)
		}
		if pf.Segment.TfdtRaw != w.TfdtRaw {
			t.Errorf("%s: tfdt = %d, want %d", in.File,
				pf.Segment.TfdtRaw, w.TfdtRaw)
		}
		if pf.Segment.TfdtBytes != w.TfdtBytes {
			t.Errorf("%s: tfdt width = %d, want %d", in.File,
				pf.Segment.TfdtBytes, w.TfdtBytes)
		}
	}
}

func TestParseTruncatedBoxReportsExactOffset(t *testing.T) {
	b, _, _ := parseBundle(t, 7, []fixture.FaultKind{fixture.FaultTruncated})
	var injected *fixture.Fault
	for i := range b.Faults {
		if b.Faults[i].Kind == fixture.FaultTruncated {
			injected = &b.Faults[i]
		}
	}
	if injected == nil {
		t.Fatal("truncated fault not injected")
	}
	seg := findFixtureSeg(b, injected.Representation, injected.File)
	_, err := ParseFile(seg.Name, seg.Data)
	if err == nil {
		t.Fatal("truncated segment parsed without error")
	}
	te := asTrace(err)
	if te.Code != ErrTruncatedBox {
		t.Errorf("code = %s, want %s", te.Code, ErrTruncatedBox)
	}
	// The located offset must equal the fixture's recorded mdat header offset.
	if te.Offset != injected.Offset {
		t.Errorf("offset = %d, want fixture offset %d", te.Offset, injected.Offset)
	}
}

func TestParseNeverReadsOutOfBounds(t *testing.T) {
	// A header claiming 1 GB inside a tiny file must fail at its own offset
	// rather than panicking or attempting a huge read.
	malformed := []byte{
		0, 0, 0, 8, 'm', 'd', 'a', 't', // valid 8-byte header
		0xFF, 0xFF, 0xFF, 0xFF, 'm', 'o', 'o', 'f', // absurd size
		1, 2, 3,
	}
	_, err := WalkBoxes(malformed)
	if err == nil {
		t.Fatal("oversized box was not rejected")
	}
	te := asTrace(err)
	if te.Code != ErrTruncatedBox || te.Offset != 8 {
		t.Errorf("got %v, want TRUNCATED_BOX at offset 8", err)
	}
}

func TestScanDetectsAllFaultClassesAtFixtureOffsets(t *testing.T) {
	kinds := []fixture.FaultKind{
		fixture.FaultGap, fixture.FaultTfdtBackstep,
		fixture.FaultTruncated, fixture.FaultChecksum,
	}
	b, inputs, _ := parseBundle(t, 7, kinds)
	scan := NewScanner().Scan(inputs)

	got := map[ErrorCode]int{}
	for _, f := range scan.Faults {
		got[f.Code]++
	}
	for _, want := range []ErrorCode{
		ErrSequenceGap, ErrTfdtBackstep, ErrTruncatedBox,
	} {
		if got[want] == 0 {
			t.Errorf("fault %s not detected; got %v", want, got)
		}
	}
	// Scanner-level faults (gap, backstep, truncation) must carry the exact
	// fixture-recorded offset for the same file and representation. Checksum
	// faults are detected one layer later (VerifyChecksums) and checked below.
	fixtureByKey := map[string]fixture.Fault{}
	for _, f := range b.Faults {
		if f.Kind == fixture.FaultChecksum {
			continue
		}
		fixtureByKey[f.Representation+"\x00"+f.File] = f
	}
	for _, f := range scan.Faults {
		want, ok := fixtureByKey[f.Representation+"\x00"+f.File]
		if !ok {
			t.Errorf("unexpected scanner fault file %s/%s", f.Representation, f.File)
			continue
		}
		if f.Offset != want.Offset {
			t.Errorf("%s/%s: reported offset %d != fixture offset %d",
				f.Representation, f.File, f.Offset, want.Offset)
		}
	}

	// Checksum faults come from the verifier, not the structural scanner.
	expected := map[string]string{}
	var checksumFixture *fixture.Fault
	for i := range b.Faults {
		if b.Faults[i].Kind == fixture.FaultChecksum {
			checksumFixture = &b.Faults[i]
		}
	}
	for _, s := range b.Segments {
		expected[s.Name] = s.Checksum
	}
	var recs []SegmentRecord
	for _, rs := range scan.Reps {
		recs = append(recs, rs.Records...)
	}
	cr := VerifyChecksums(recs, expected)
	var checkFault *ChecksumResult
	for i := range cr {
		if !cr[i].OK {
			checkFault = &cr[i]
		}
	}
	if checkFault == nil {
		t.Fatal("checksum mismatch was not detected")
	}
	if checksumFixture == nil {
		t.Fatal("fixture recorded no checksum fault")
	}
	if checkFault.Interval.From != checksumFixture.Offset {
		t.Errorf("checksum located at %d, want fixture offset %d",
			checkFault.Interval.From, checksumFixture.Offset)
	}
}

func TestScanIsDeterministic(t *testing.T) {
	kinds := []fixture.FaultKind{
		fixture.FaultGap, fixture.FaultTfdtBackstep,
		fixture.FaultTruncated, fixture.FaultChecksum,
	}
	_, inputs, _ := parseBundle(t, 7, kinds)
	s := NewScanner()
	first := s.Scan(inputs)
	second := s.Scan(inputs)
	h1, err := CanonicalJSON(first.Faults)
	if err != nil {
		t.Fatal(err)
	}
	h2, err := CanonicalJSON(second.Faults)
	if err != nil {
		t.Fatal(err)
	}
	if string(h1) != string(h2) {
		t.Error("repeated scans produced different fault orderings")
	}
}

func findFixtureSeg(b *fixture.Bundle, rep, name string) fixture.SegmentFile {
	for _, s := range b.Segments {
		if s.Rep.Name == rep && s.Name == name {
			return s
		}
	}
	panic("fixture segment not found: " + name)
}
