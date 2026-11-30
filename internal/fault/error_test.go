package fault

import (
	"errors"
	"fmt"
	"testing"
)

func TestErrorFormat(t *testing.T) {
	err := New(CodeIndexOutOfRange, 37, "entry 2 points past unit 1")
	want := "E_INDEX_OUT_OF_RANGE (offset=37): entry 2 points past unit 1"
	if err.Error() != want {
		t.Fatalf("got %q want %q", err.Error(), want)
	}
	if CodeOf(err) != CodeIndexOutOfRange {
		t.Fatal("wrong code")
	}
	if OffsetOf(err) != 37 {
		t.Fatal("wrong offset")
	}
}

func TestUnknownOffsetOmitted(t *testing.T) {
	err := New(CodeBudgetExceeded, OffsetUnknown, "over budget")
	if got := err.Error(); got != "E_BUDGET_EXCEEDED: over budget" {
		t.Fatalf("got %q", got)
	}
	if OffsetOf(err) != OffsetUnknown {
		t.Fatal("expected unknown offset")
	}
}

func TestWrapChain(t *testing.T) {
	inner := New(CodeStreamTruncated, 12, "unit runs past end")
	outer := Wrap(CodeContainerTruncated, OffsetUnknown, inner, "reading mdat")
	if !errors.Is(outer, inner) {
		t.Fatal("wrapped error not reachable")
	}
	fe, ok := From(outer)
	if !ok || fe.Code != CodeContainerTruncated {
		t.Fatalf("From()=%v %v", fe, ok)
	}
	if CodeOf(inner) != CodeStreamTruncated {
		t.Fatal("inner code lost")
	}
}

func TestWithOffsetDoesNotMutate(t *testing.T) {
	orig := New(CodeIndexBadHeader, 5, "x")
	moved := orig.WithOffset(9)
	if orig.Offset != 5 || moved.Offset != 9 {
		t.Fatalf("orig=%d moved=%d", orig.Offset, moved.Offset)
	}
}

func TestExitCodes(t *testing.T) {
	if ExitCode(nil) != ExitOK {
		t.Fatal("nil must be 0")
	}
	if ExitCode(New(CodeUsage, OffsetUnknown, "bad flag")) != ExitInput {
		t.Fatal("input errors must be 2")
	}
	if ExitCode(Interrupted("migrate-1")) != ExitInterrupted {
		t.Fatal("interrupt must be 3")
	}
	if ExitCode(fmt.Errorf("plain")) != ExitInput {
		t.Fatal("uncoded errors must map to 2")
	}
	if !IsInterrupted(Interrupted("x")) {
		t.Fatal("IsInterrupted")
	}
}

func TestStableCodesAreUnique(t *testing.T) {
	codes := []Code{
		CodeStreamEmpty, CodeStreamTruncated, CodeStreamBadHeader,
		CodeStreamBadUnit, CodeStreamOversize, CodeStreamInertByte,
		CodeCodecUnsupported,
		CodeIndexEmpty, CodeIndexBadHeader, CodeIndexOutOfRange,
		CodeIndexNotKeyframe, CodeIndexNotMonotonic, CodeIndexDuplicate,
		CodeContainerUnreadable, CodeContainerMissingBox, CodeContainerBadBox,
		CodeContainerTruncated, CodeContainerOversize,
		CodeTrackMissing, CodeTrackDuplicate, CodeTrackTimeRegression,
		CodeTrackSliceOutOfRange, CodeTrackBadTimescale, CodeTrackTooMany,
		CodeSegmentEmpty, CodeSegmentOutOfRange, CodeSegmentRTPSequence,
		CodeSegmentRTPBoundary, CodeSegmentOversize,
		CodeManifestUnreadable, CodeManifestVersion, CodeManifestUnknown,
		CodeManifestInvalid,
		CodeMigrationVersion, CodeMigrationStage, CodeRollbackState,
		CodeRollbackMixed, CodeBudgetExceeded, CodeQualityThreshold,
		CodePublishState, CodeDecodeFailed, CodePixelFailed, CodeLoudness,
		CodeInterrupted, CodeUsage,
	}
	seen := map[Code]bool{}
	for _, c := range codes {
		if c == "" {
			t.Fatal("empty code")
		}
		if seen[c] {
			t.Fatalf("duplicate code %s", c)
		}
		seen[c] = true
	}
}
