package demux

import (
	"testing"

	"mediacross/internal/fixture"
	"mediacross/internal/report"
)

// TestMidHeaderTruncationLocatesOffset cuts the file in the middle of a box
// header, which must be reported at the offset where the header became
// unreadable rather than as a generic failure.
func TestMidHeaderTruncationLocatesOffset(t *testing.T) {
	data := fixture.MP4Normal()
	// ftyp is 28 bytes, then mdat; cut at 30 so only 2 header bytes remain.
	_, err := openBytes(t, data[:30], FormatMP4)
	f := report.AsFault(err)
	if f == nil || f.Class != report.ClassTruncated {
		t.Fatalf("err = %v", err)
	}
	if f.Offset.Value != 28 {
		t.Fatalf("offset = %d, want 28", f.Offset.Value)
	}
}

// TestTSTruncationLocatesLastPacket cuts a TS file mid-packet.
func TestTSTruncationLocatesLastPacket(t *testing.T) {
	data := fixture.TSNormal()
	cut := len(data) - 100
	_, err := openBytes(t, data[:cut], FormatTS)
	var multi *report.Multi
	if !report.AsMulti(err, &multi) {
		t.Fatalf("err = %v", err)
	}
	found := false
	for _, f := range multi.Faults {
		if f.Class == report.ClassTruncated && f.Offset.Value == int64(cut/188*188) {
			found = true
		}
	}
	if !found {
		t.Fatalf("no truncation fault at the last whole packet: %+v", multi.Faults)
	}
}

// TestInvalidPESTimestampIsLocated flips a PTS marker bit.
func TestInvalidPESTimestampIsLocated(t *testing.T) {
	data := fixture.TSNormal()
	// Locate the first PES start (after PAT and PMT packets) and clobber the
	// PTS marker bit in its first timestamp byte.
	off := 2 * 188
	// PES header starts at packet payload; find the 00 00 01 prefix.
	start := -1
	for i := off; i+4 < len(data); i++ {
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 {
			start = i
			break
		}
	}
	if start < 0 {
		t.Fatal("no PES start found")
	}
	// PTS is 9 bytes after the start code; its first byte's low bit is a marker.
	data[start+9] &^= 0x01
	_, err := openBytes(t, data, FormatTS)
	if err == nil {
		t.Fatal("expected an invalid-timestamp fault")
	}
	var multi *report.Multi
	if !report.AsMulti(err, &multi) {
		t.Fatalf("err = %v", err)
	}
	found := false
	for _, f := range multi.Faults {
		if f.Class == report.ClassInvalidTimestamp {
			found = true
		}
	}
	if !found {
		t.Fatalf("no invalid-timestamp fault: %+v", multi.Faults)
	}
}

// TestUnsupportedFormatDeclaredFails proves a mismatched declared format never
// reaches a parser.
func TestUnsupportedFormatDeclaredFails(t *testing.T) {
	_, err := openBytes(t, fixture.MP4Normal(), Format("mkv"))
	f := report.AsFault(err)
	if f == nil || f.Class != report.ClassUnsupportedFormat {
		t.Fatalf("err = %v", err)
	}
}

// TestSampleLimitEnforced proves a sample over the configured limit is refused
// before it is buffered.
func TestSampleLimitEnforced(t *testing.T) {
	data := fixture.MP4Normal()
	a, err := OpenReaderAt(newBytesReaderAt(data), int64(len(data)), "s", FormatMP4,
		Options{MaxSampleSize: 8})
	if err != nil {
		t.Fatal(err)
	}
	tr := a.Tracks[0]
	_, err = a.ReadSample(tr, tr.Samples[0])
	f := report.AsFault(err)
	if f == nil || f.Class != report.ClassSampleTooLarge {
		t.Fatalf("err = %v", err)
	}
}
