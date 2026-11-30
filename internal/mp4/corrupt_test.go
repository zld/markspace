package mp4

import (
	"bytes"
	"encoding/binary"
	"testing"

	merrors "rtrepair/internal/errors"
)

// corruptDataOffset rewrites the trun DataOffset (a signed int32 located a
// fixed distance into the trun box) to point far beyond the mdat payload.
func corruptDataOffset(t *testing.T, data []byte) []byte {
	t.Helper()
	out := append([]byte(nil), data...)
	// Locate the first "trun" box header by scanning the byte stream.
	idx := bytes.Index(out, []byte("trun"))
	if idx < 0 {
		t.Fatal("no trun box found")
	}
	// Layout at idx-4: [size(4)]["trun"][version+flags(4)][sampleCount(4)]
	// [dataOffset int32] -> dataOffset starts at idx + 4 + 4 + 4
	pos := idx + 12
	binary.BigEndian.PutUint32(out[pos:pos+4], 0x7fffffff)
	return out
}

func TestScanRejectsOutOfRangeFragment(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFragmented(NewWriteSeeker(&buf), normalSpec()); err != nil {
		t.Fatalf("write: %v", err)
	}
	corrupt := corruptDataOffset(t, buf.Bytes())

	scan, hardErr := ScanTrace(bytes.NewReader(corrupt), "trace.mp4")
	if hardErr != nil {
		t.Fatalf("expected structured problems, not a hard error: %v", hardErr)
	}
	if len(scan.Fragments) != 1 {
		t.Fatalf("second valid fragment should survive, got %d fragments", len(scan.Fragments))
	}
	var found bool
	for _, p := range scan.Problems {
		if p.Reason == merrors.ReasonOutOfRange && p.Stage == merrors.StageMP4 && p.Offset >= 0 {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected out-of-range problem with track/offset, got %+v", scan.Problems)
	}
}
