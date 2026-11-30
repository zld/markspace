package verify

import (
	"strings"
	"testing"

	"github.com/zld/rtx/internal/clock"
	"github.com/zld/rtx/internal/fixture"
)

func TestCheckReportsBackwardSource(t *testing.T) {
	root := t.TempDir()
	src := root + "/backward.mp4"
	if err := fixture.Write(src, fixture.Backward()); err != nil {
		t.Fatal(err)
	}
	_, err := Check(src, root+"/missing", 64000, 0, DefaultTolerances())
	if err == nil {
		t.Fatal("expected a timeline error")
	}
	if !clock.HasKind(err, clock.ErrBackward) {
		t.Fatalf("want backward kind, got %v", err)
	}
	e, ok := clock.AsError(err)
	if !ok || e.TrackID != 1 || e.Sample != 7 {
		t.Fatalf("error not located: %+v", e)
	}
	if !strings.Contains(err.Error(), "track=1") {
		t.Fatalf("message should name the track: %v", err)
	}
}

func TestCheckReportsTruncatedSource(t *testing.T) {
	root := t.TempDir()
	src := root + "/truncated.mov"
	if err := fixture.Write(src, fixture.Truncated()); err != nil {
		t.Fatal(err)
	}
	_, err := Check(src, root+"/missing", 64000, 0, DefaultTolerances())
	if err == nil || !clock.HasKind(err, clock.ErrTruncated) {
		t.Fatalf("want truncated, got %v", err)
	}
	e, _ := clock.AsError(err)
	if e.TrackID != 1 || e.Sample < 0 && e.Offset <= 0 {
		t.Fatalf("truncation not located: %+v", e)
	}
}
