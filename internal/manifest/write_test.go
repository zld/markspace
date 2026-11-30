package manifest

import (
	"strings"
	"testing"

	"mediasync/internal/mserr"
)

func sampleDoc(t *testing.T) *Document {
	t.Helper()
	d, err := Build(90000,
		[]Source{
			{Role: "video-1", Name: "video:1", Digest: "aa", Bytes: 10},
			{Role: "subtitle", Name: "subs:en", Digest: "bb", Bytes: 20},
		},
		[]Segment{
			{Number: 1, Start: 0, End: 90000, Duration: 90000, Renditions: []string{"video:2", "video:1"}},
			{Number: 2, Start: 90000, End: 180000, Duration: 90000, Renditions: []string{"video:1", "video:2"}},
		},
		nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestBuildNormalisesOrder(t *testing.T) {
	d := sampleDoc(t)
	if d.Sources[0].Role != "subtitle" {
		t.Fatalf("sources not sorted by role: %+v", d.Sources)
	}
	if d.Segments[0].Renditions[0] != "video:1" {
		t.Fatalf("renditions not sorted")
	}
}

func TestDigestDeterministic(t *testing.T) {
	d1 := sampleDoc(t)
	d2 := sampleDoc(t)
	h1, err := d1.Digest()
	if err != nil {
		t.Fatal(err)
	}
	h2, err := d2.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if h1 != h2 {
		t.Fatalf("digests differ: %s vs %s", h1, h2)
	}
}

func TestDigestChangesWithInputOrder(t *testing.T) {
	// Two Build calls with sources supplied in opposite order must yield
	// the same digest because Build sorts.
	a, _ := Build(90000, []Source{{Role: "a", Name: "x", Digest: "1", Bytes: 1}, {Role: "b", Name: "y", Digest: "2", Bytes: 2}},
		[]Segment{{Number: 1, Start: 0, End: 10, Duration: 10}}, nil, nil)
	b, _ := Build(90000, []Source{{Role: "b", Name: "y", Digest: "2", Bytes: 2}, {Role: "a", Name: "x", Digest: "1", Bytes: 1}},
		[]Segment{{Number: 1, Start: 0, End: 10, Duration: 10}}, nil, nil)
	ha, _ := a.Digest()
	hb, _ := b.Digest()
	if ha != hb {
		t.Fatalf("order-dependent digest: %s vs %s", ha, hb)
	}
}

func TestBuildRejectsInconsistentSegments(t *testing.T) {
	// Duration mismatch.
	_, err := Build(90000, nil, []Segment{{Number: 1, Start: 0, End: 10, Duration: 5}}, nil, nil)
	if !mserr.HasCode(err, mserr.Internal) {
		t.Fatalf("expected Internal for duration mismatch, got %v", err)
	}
	// Overlap.
	_, err = Build(90000, nil, []Segment{
		{Number: 1, Start: 0, End: 10, Duration: 10},
		{Number: 2, Start: 5, End: 15, Duration: 10},
	}, nil, nil)
	if !mserr.HasCode(err, mserr.Overlap) {
		t.Fatalf("expected Overlap, got %v", err)
	}
	// Non-positive duration.
	_, err = Build(90000, nil, []Segment{{Number: 1, Start: 10, End: 10, Duration: 0}}, nil, nil)
	if !mserr.HasCode(err, mserr.InvalidRange) {
		t.Fatalf("expected InvalidRange, got %v", err)
	}
	// Empty range.
	_, err = Build(0, nil, nil, nil, nil)
	if !mserr.HasCode(err, mserr.OutOfBounds) {
		t.Fatalf("expected OutOfBounds, got %v", err)
	}
}

func TestParseRoundTrip(t *testing.T) {
	d := sampleDoc(t)
	b, err := d.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	h1, _ := d.Digest()
	h2, _ := got.Digest()
	if h1 != h2 {
		t.Fatalf("round-trip digest changed: %s vs %s", h1, h2)
	}
}

func TestParseRejectsUnknownFields(t *testing.T) {
	if _, err := Parse([]byte(`{"version":1,"timebase_ticks_per_second":90000,"unknown":1}`)); !mserr.HasCode(err, mserr.CheckpointInvalid) {
		t.Fatalf("expected CheckpointInvalid, got %v", err)
	}
}

func TestParseRejectsBadVersion(t *testing.T) {
	if _, err := Parse([]byte(`{"version":99,"timebase_ticks_per_second":90000}`)); !mserr.HasCode(err, mserr.CheckpointInvalid) {
		t.Fatalf("expected CheckpointInvalid, got %v", err)
	}
}

func TestBytesEndsWithSingleNewline(t *testing.T) {
	d := sampleDoc(t)
	b, err := d.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if len(b) == 0 || b[len(b)-1] != '\n' || (len(b) > 1 && b[len(b)-2] == '\n') {
		t.Fatalf("marshal must end with exactly one newline")
	}
	if strings.Count(string(b), "\n") != 1 {
		t.Fatalf("no embedded newlines expected in compact JSON")
	}
}
