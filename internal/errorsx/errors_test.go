package errorsx

import (
	"errors"
	"fmt"
	"testing"
)

func TestStructuredError(t *testing.T) {
	e := New(CatTruncatedBox, "in/seg-1.m4s", 1, "box declares 128 bytes, 12 remain")
	if e.Error() != "truncated_box: path=in/seg-1.m4s segment=1: box declares 128 bytes, 12 remain" {
		t.Fatalf("unexpected message: %q", e.Error())
	}
	if !Is(e, CatTruncatedBox) || Is(e, CatMalformed) {
		t.Fatal("category predicate wrong")
	}
	wrapped := fmt.Errorf("open: %w", e)
	se, ok := AsError(wrapped)
	if !ok || se.Segment != 1 || !errors.Is(wrapped, e) {
		t.Fatal("error chain propagation broken")
	}
	noSeg := New(CatPathEscape, "in/m.m3u8", -1, "escape")
	if noSeg.Error() != "path_escape: path=in/m.m3u8: escape" {
		t.Fatalf("no-segment message wrong: %q", noSeg.Error())
	}
}
