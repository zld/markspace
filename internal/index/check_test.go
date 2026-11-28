package index

import (
	"strings"
	"testing"

	"mediasync/internal/bitstream"
	"mediasync/internal/fault"
)

// streamWithKeyframes builds an H.264 stream whose IDR units land at known
// byte offsets.
func streamWithKeyframes(t *testing.T, offsets []int) ([]byte, []int) {
	t.Helper()
	var stream []byte
	var starts []int
	for i := 0; i < 6; i++ {
		// Pad so each unit starts at a predictable, distinct offset.
		for len(stream) < (i+1)*40 {
			stream = append(stream, 0x00)
		}
		starts = append(starts, len(stream))
		if i == 1 || i == 4 {
			stream = append(stream, 0, 0, 0, 1, 0x65, 0x88, 0x84, 0x00) // IDR
		} else {
			stream = append(stream, 0, 0, 0, 1, 0x41, 0x9a, 0x00) // non-IDR
		}
	}
	_ = offsets
	return stream, starts
}

func TestParseAndFormatRoundTrip(t *testing.T) {
	src := "# index\ntimescale note\n1,8,0\n2,48,3000\n"
	idx, err := Parse(strings.NewReader(src), 90000)
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Entries) != 2 {
		t.Fatalf("entries = %d, want 2 (bad line skipped)", len(idx.Entries))
	}
	if idx.Faults.Errors() != 1 {
		t.Fatalf("expected one unreadable-line fault: %+v", idx.Faults.Faults)
	}
	idx2, err := Parse(strings.NewReader(string(idx.Format())), 90000)
	if err != nil {
		t.Fatal(err)
	}
	// Line numbers legitimately differ after reformatting; compare the
	// payload fields only.
	if len(idx2.Entries) != 2 {
		t.Fatalf("round trip entries = %d", len(idx2.Entries))
	}
	a, b := idx2.Format(), idx.Format()
	if strings.Count(string(a), "\n") != strings.Count(string(b), "\n") {
		t.Fatalf("round trip line count differs:\n%s\n%s", a, b)
	}
	for i := range idx.Entries {
		x, y := idx2.Entries[i], idx.Entries[i]
		x.Line, y.Line = 0, 0
		if x != y {
			t.Fatalf("round trip mismatch at %d: %+v vs %+v", i, x, y)
		}
	}
}

func TestParseRejectsBadValues(t *testing.T) {
	idx, _ := Parse(strings.NewReader("0,10,0\n1,-4,0\n2,10,-1\n"), 90000)
	if len(idx.Entries) != 0 || idx.Faults.Errors() != 3 {
		t.Fatalf("want 3 faults and no entries, got %+v", idx.Faults.Faults)
	}
	if _, err := Parse(strings.NewReader("1,2,3\n"), 0); err == nil {
		t.Fatal("zero timescale must fail")
	}
	empty, _ := Parse(strings.NewReader("# none\n"), 90000)
	if !empty.Faults.HasErrors() {
		t.Fatal("empty index must be reported")
	}
}

func TestCheckMatchesScannedKeyframes(t *testing.T) {
	stream, _ := streamWithKeyframes(t, nil)
	scan, _ := bitstream.Scan(bitstream.CodecH264, stream, int64(len(stream)))
	if scan.Keyframes != 2 {
		t.Fatalf("fixture keyframes = %d", scan.Keyframes)
	}
	var idx Index
	idx.Timescale = 90000
	for _, u := range scan.Units {
		if u.Keyframe {
			idx.Entries = append(idx.Entries, Entry{Sample: u.Index + 1, Offset: u.Start, PTS: int64(u.Index) * 3000})
		}
	}
	rep := Check(idx, scan, 0, 0)
	if rep.HasErrors() {
		t.Fatalf("clean index reported faults: %+v", rep.Faults)
	}
}

func TestCheckDuplicateAndMislabeled(t *testing.T) {
	stream, starts := streamWithKeyframes(t, nil)
	scan, _ := bitstream.Scan(bitstream.CodecH264, stream, int64(len(stream)))
	var idx Index
	idx.Timescale = 90000
	key := 0
	for _, u := range scan.Units {
		if u.Keyframe {
			key = u.Index
			idx.Entries = append(idx.Entries, Entry{Sample: u.Index + 1, Offset: u.Start, PTS: int64(u.Index) * 3000})
		}
	}
	// Duplicate the first keyframe row.
	idx.Entries = append(idx.Entries, idx.Entries[0])
	// Mislable a non-keyframe unit start as a keyframe.
	nonKeyOffset := int64(starts[0])
	idx.Entries = append(idx.Entries, Entry{Sample: key + 2, Offset: nonKeyOffset, PTS: 9000})
	rep := Check(idx, scan, 0, 0)
	counts := map[fault.Kind]int{}
	for _, f := range rep.Faults {
		counts[f.Kind]++
	}
	if counts[fault.KindIndexDuplicate] == 0 {
		t.Fatalf("duplicate not detected: %+v", rep.Faults)
	}
	if counts[fault.KindIndexMislabeled] == 0 {
		t.Fatalf("mislabel not detected: %+v", rep.Faults)
	}
	for _, f := range rep.Faults {
		if f.Kind == fault.KindIndexDuplicate && f.Bytes == nil {
			t.Fatalf("duplicate offset fault must carry a byte range: %+v", f)
		}
	}
}

func TestCheckOutOfRangeAndInterval(t *testing.T) {
	stream, _ := streamWithKeyframes(t, nil)
	scan, _ := bitstream.Scan(bitstream.CodecH264, stream, int64(len(stream)))
	var idx Index
	idx.Timescale = 90000
	idx.Entries = []Entry{
		{Sample: 999, Offset: 8, PTS: 0},
		{Sample: 2, Offset: int64(len(stream)) + 50, PTS: 100},
	}
	rep := Check(idx, scan, 0, 0)
	if rep.Errors() < 2 {
		t.Fatalf("out-of-range entries not reported: %+v", rep.Faults)
	}
	foundSample := false
	for _, f := range rep.Faults {
		if f.Kind == fault.KindIndexOutOfRange && strings.Contains(f.Detail, "sample 999") {
			foundSample = true
		}
	}
	if !foundSample {
		t.Fatalf("sample out of range not located: %+v", rep.Faults)
	}
}

func TestCheckBaseOffsetTranslation(t *testing.T) {
	stream, _ := streamWithKeyframes(t, nil)
	scan, _ := bitstream.Scan(bitstream.CodecH264, stream, int64(len(stream)))
	const base = 1000
	var idx Index
	idx.Timescale = 90000
	for _, u := range scan.Units {
		if u.Keyframe {
			idx.Entries = append(idx.Entries, Entry{Sample: u.Index + 1, Offset: base + u.Start, PTS: 0})
		}
	}
	if rep := Check(idx, scan, base, 0); rep.HasErrors() {
		t.Fatalf("base offset translation broken: %+v", rep.Faults)
	}
	// The same entries without translation must be out of range.
	if rep := Check(idx, scan, 0, 0); !rep.HasErrors() {
		t.Fatal("expected out-of-range faults without translation")
	}
}
