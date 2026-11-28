package fault

import (
	"strings"
	"testing"
)

func TestFaultStringAndSort(t *testing.T) {
	r := &Report{Stage: "bitstream"}
	r.Add(Fault{TrackID: 2, HasTrack: true, Kind: KindIllegalLength, Bytes: &ByteRange{Start: 40, End: 41}})
	r.Add(Fault{Stage: "index", Kind: KindIndexDuplicate, Detail: "sample 3"})
	r.Add(Fault{TrackID: 1, HasTrack: true, Kind: KindMissingAnchor, Detail: "cue-2"})
	r.Add(Fault{Kind: KindIndexOutOfRange, Severity: SevWarning, Detail: "offset past EOF"})

	if got, want := r.Errors(), 3; got != want {
		t.Fatalf("errors = %d, want %d", got, want)
	}
	if got, want := r.Warnings(), 1; got != want {
		t.Fatalf("warnings = %d, want %d", got, want)
	}
	sorted := r.Sorted()
	for _, f := range sorted {
		if f.Stage == "" {
			t.Fatalf("stage stamped from report missing: %+v", f)
		}
	}
	if sorted[0].TrackID != 0 || sorted[len(sorted)-1].TrackID != 2 {
		t.Fatalf("unexpected sort order: %+v", sorted)
	}
	line := sorted[len(sorted)-1].String()
	for _, want := range []string{"bitstream", "error", "illegal-length", "track=2", "bytes=[40,41)"} {
		if !strings.Contains(line, want) {
			t.Fatalf("String() = %q, missing %q", line, want)
		}
	}
}

func TestRanges(t *testing.T) {
	if !(ByteRange{Start: 3, End: 8}).Valid() || (ByteRange{Start: 8, End: 3}).Valid() {
		t.Fatal("byte range validity")
	}
	if (ByteRange{Start: 3, End: 8}).Len() != 5 {
		t.Fatal("byte range length")
	}
	if !(TickRange{Start: 0, End: 10, Base: "90000/1"}).Valid() {
		t.Fatal("tick range should be valid")
	}
	if (TickRange{Start: 0, End: 10, Base: "90000/1"}).String() != "[0,10)@90000/1" {
		t.Fatal("tick range string")
	}
	if (TickRange{Start: 5, End: 4}).Valid() {
		t.Fatal("negative tick range must be invalid")
	}
}

func TestCollector(t *testing.T) {
	c := NewCollector("audio")
	c.Errorf(KindOverflow, "tick %d", 12)
	c.Add(Fault{Kind: KindAlignment, Severity: SevWarning})
	if got := c.Errors(); got != 1 {
		t.Fatalf("errors = %d, want 1", got)
	}
	rep := c.Report()
	if rep.Stage != "audio" || len(rep.Faults) != 2 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if rep.Faults[0].Detail != "tick 12" {
		t.Fatalf("detail = %q", rep.Faults[0].Detail)
	}
}
