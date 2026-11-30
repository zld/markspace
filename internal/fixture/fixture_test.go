package fixture

import (
	"testing"

	"mediacore/internal/ebml"
)

func TestValidFixtureParses(t *testing.T) {
	doc, merr := ebml.ParseDocument(Generate(CaseValid), ebml.ParseBudget)
	if merr != nil {
		t.Fatalf("valid fixture must parse: %v", merr)
	}
	if len(doc.Tracks) != 2 {
		t.Fatalf("tracks=%d want 2", len(doc.Tracks))
	}
	wantBlocks := 2 * 4
	if len(doc.Events) != wantBlocks {
		t.Fatalf("events=%d want %d", len(doc.Events), wantBlocks)
	}
	// Every event must carry a nanosecond anchor and raw offset.
	for _, ev := range doc.Events {
		if ev.Nanos == 0 && ev.AbsTicks != 0 {
			t.Fatalf("event missing nanos: %+v", ev)
		}
		if ev.HeaderOff < 0 {
			t.Fatalf("event missing offset: %+v", ev)
		}
	}
}

func TestDeterministicGeneration(t *testing.T) {
	a := Generate(CaseValid)
	b := Generate(CaseValid)
	if len(a) != len(b) {
		t.Fatal("length differs across generations")
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("fixture non-deterministic at byte %d", i)
		}
	}
}

func TestUnknownLengthFixture(t *testing.T) {
	doc, merr := ebml.ParseDocument(Generate(CaseUnknownLength), ebml.ParseBudget)
	if merr != nil {
		t.Fatalf("unknown-length segment must end at EOF: %v", merr)
	}
	if len(doc.Events) == 0 {
		t.Fatal("unknown-length fixture lost its blocks")
	}
}

// Cross-stage propagation #1: a truncated VINT is a fatal parse error that
// must stop the pipeline before transform/validate run.
func TestTruncatedVINTFatalPropagation(t *testing.T) {
	_, merr := ebml.ParseDocument(Generate(CaseTruncatedVINT), ebml.ParseBudget)
	if merr == nil {
		t.Fatal("truncated VINT must be fatal")
	}
	if merr.Code != ebml.CodeTruncatedVINT {
		t.Fatalf("code=%s want %s", merr.Code, ebml.CodeTruncatedVINT)
	}
	if merr.Stage != "parse" || merr.Offset < 0 {
		t.Fatalf("fatal error must anchor stage and offset: %+v", merr)
	}
}

func TestOutOfBoundsFatal(t *testing.T) {
	_, merr := ebml.ParseDocument(Generate(CaseOutOfBounds), ebml.ParseBudget)
	if merr == nil || merr.Code != ebml.CodeOutOfBounds {
		t.Fatalf("got %v want %s", merr, ebml.CodeOutOfBounds)
	}
}

// Cross-stage recovery #2: a duplicate block is isolated as recoverable while
// the rest of the document still parses into events.
func TestDuplicateBlockRecovered(t *testing.T) {
	doc, merr := ebml.ParseDocument(Generate(CaseDuplicate), ebml.ParseBudget)
	if merr != nil {
		t.Fatalf("duplicate must not be fatal: %v", merr)
	}
	found := false
	for _, r := range doc.Recovered {
		if r.Code == ebml.CodeDuplicateBlock && r.Recoverable {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a recoverable duplicate, got %+v", doc.Recovered)
	}
	if len(doc.Events) < 2 {
		t.Fatal("recovered parse must still deliver the original events")
	}
}

func TestReplacementChangesAllScopes(t *testing.T) {
	base := Generate(CaseValid)
	repl := Generate(CaseReplace)
	if string(base) == string(repl) {
		t.Fatal("replacement must differ byte-for-byte")
	}
	// Both must parse independently.
	if _, merr := ebml.ParseDocument(repl, ebml.ParseBudget); merr != nil {
		t.Fatalf("replacement must parse: %v", merr)
	}
}

func TestMetadataChangeKeepsMaterial(t *testing.T) {
	base := Generate(CaseValid)
	meta := Generate(CaseMetadataChange)
	d1, _ := ebml.ParseDocument(base, ebml.ParseBudget)
	d2, _ := ebml.ParseDocument(meta, ebml.ParseBudget)
	if d1.MaterialUID != d2.MaterialUID {
		t.Fatal("metadata change must preserve the material identity")
	}
	if d1.MetaFinger == d2.MetaFinger {
		t.Fatal("metadata fingerprint seed must change")
	}
}

func TestContainerChangeReframes(t *testing.T) {
	base := Generate(CaseValid)
	cont := Generate(CaseContainerChange)
	d1, _ := ebml.ParseDocument(base, ebml.ParseBudget)
	d2, _ := ebml.ParseDocument(cont, ebml.ParseBudget)
	if d1.MaterialUID != d2.MaterialUID || d1.MetaFinger != d2.MetaFinger {
		t.Fatal("container change must keep material and metadata identity")
	}
	if len(d2.Events) != len(d1.Events) {
		t.Fatal("reframing must preserve block count")
	}
}

func TestAllCasesCovered(t *testing.T) {
	for _, name := range AllCases {
		b := Generate(name)
		if len(b) == 0 {
			t.Fatalf("case %s produced empty output", name)
		}
	}
}

func TestSilenceFixture(t *testing.T) {
	doc, merr := ebml.ParseDocument(Generate(CaseSilence), ebml.ParseBudget)
	if merr != nil {
		t.Fatalf("silence fixture must parse: %v", merr)
	}
	if len(doc.Events) == 0 {
		t.Fatal("silence fixture must retain its blocks")
	}
}
