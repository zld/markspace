package ebml

import (
	"testing"
)

func encUint(id uint32, v uint64) []byte {
	var body []byte
	for x := v; x > 0; x >>= 8 {
		body = append([]byte{byte(x)}, body...)
	}
	if v == 0 {
		body = []byte{0}
	}
	return encElement(id, body)
}

func encElement(id uint32, body []byte) []byte {
	return append(append(EncodeElementID(id), EncodeVINT(uint64(len(body)))...), body...)
}

func encUnknown(id uint32, body []byte) []byte {
	// On the wire only the width-1 all-FF marker is self-delimiting.
	return append(append(EncodeElementID(id), 0xFF), body...)
}

// mkSegment wraps children in a known-size Segment element.
func mkSegment(children ...[]byte) []byte {
	var body []byte
	for _, c := range children {
		body = append(body, c...)
	}
	return encElement(IDSegment, body)
}

func TestVINTRoundTrip(t *testing.T) {
	// Boundary values for each VINT width (all-ones is reserved unknown).
	cases := []uint64{0, 1, 0x7E, 0x7F + 1, 0x3FFE, 0x3FFF + 1, 1 << 28, 1<<56 - 2}
	for _, v := range cases {
		b := EncodeVINT(v)
		got, err := DecodeVINT(b, 0)
		if err != nil {
			t.Fatalf("decode %#x: %v", v, err)
		}
		if got.Value != v || got.Unknown {
			t.Fatalf("round trip %#x => %#x unknown=%v width=%d", v, got.Value, got.Unknown, got.Width)
		}
	}
}

func TestVINTUnknownMarker(t *testing.T) {
	// The canonical unknown marker is an all-0xFF VINT. On the wire its
	// width is self-delimiting only for width 1; wider forms require the
	// element context, which the parser supplies via DecodeVINTAtWidth.
	b := EncodeVINTWidth(0, 1, true)
	if len(b) != 1 || b[0] != 0xFF {
		t.Fatalf("width-1 marker must be FF, got % x", b)
	}
	got, err := DecodeVINT(b, 0)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !got.Unknown || got.Width != 1 {
		t.Fatalf("unknown=%v width=%d", got.Unknown, got.Width)
	}
	for w := 2; w <= 8; w++ {
		wide := EncodeVINTWidth(0, w, true)
		if len(wide) != w {
			t.Fatalf("width %d: encoded length %d", w, len(wide))
		}
		for _, x := range wide {
			if x != 0xFF {
				t.Fatalf("width %d: marker octet %02X != FF", w, x)
			}
		}
		// With the context-supplied width the decoder recognizes unknown.
		rg, err := DecodeVINTAtWidth(wide, 0, w)
		if err != nil {
			t.Fatalf("width %d: %v", w, err)
		}
		if !rg.Unknown || rg.Width != w {
			t.Fatalf("width %d: unknown=%v width=%d", w, rg.Unknown, rg.Width)
		}
	}
}

func TestVINTErrors(t *testing.T) {
	if _, err := DecodeVINT([]byte{0x80}, 1); err == nil {
		t.Fatal("expected error past buffer end")
	}
	if _, err := DecodeVINT([]byte{0x81}, 4); err == nil {
		t.Fatal("expected truncation")
	}
	// All-zero first octet: no length marker.
	if _, err := DecodeVINT([]byte{0x00, 0x01}, 0); err == nil {
		t.Fatal("expected illegal vint")
	}
}

func TestParseKnownAndUnknownLength(t *testing.T) {
	// Known-size Segment containing one TrackEntry; plus an unknown-size
	// Segment (legal at root) containing Info.
	known := mkSegment(encElement(IDTrackEntry, encUint(IDTrackNumber, 2)))
	unknown := encUnknown(IDSegment, encElement(IDInfo, encUint(IDTimestampScale, 1_000_000)))
	doc := append(known, unknown...)

	var ids []uint32
	merr := NewReader(doc, ParseBudget).Parse(func(el *Element, _ int, p Path) *MediaError {
		ids = append(ids, el.ID)
		return nil
	})
	if merr != nil {
		t.Fatalf("parse: %v", merr)
	}
	want := []uint32{IDSegment, IDTrackEntry, IDTrackNumber, IDSegment, IDInfo, IDTimestampScale}
	if len(ids) != len(want) {
		t.Fatalf("ids=%v want %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("at %d got %08X want %08X", i, ids[i], want[i])
		}
	}
}

func TestTruncatedVINTErrorCode(t *testing.T) {
	// Valid 4-byte ID, then a size VINT (0x1A) claiming more octets than exist.
	bad := append(EncodeElementID(IDSegment), 0x1A)
	_, merr := ParseDocument(bad, ParseBudget)
	if merr == nil || merr.Code != CodeTruncatedVINT {
		t.Fatalf("got %v want %s", merr, CodeTruncatedVINT)
	}
	wantOff := int64(len(EncodeElementID(IDSegment)))
	if merr.Offset != wantOff {
		t.Fatalf("offset=%d want %d", merr.Offset, wantOff)
	}
	if merr.Path == nil {
		t.Fatalf("error path must be non-nil: %+v", merr)
	}
}

func TestOutOfBoundsLength(t *testing.T) {
	// Segment whose size VINT declares a body larger than the document.
	bad := append(EncodeElementID(IDSegment), EncodeVINT(99)...)
	_, merr := ParseDocument(bad, ParseBudget)
	if merr == nil || merr.Code != CodeOutOfBounds {
		t.Fatalf("got %v want %s", merr, CodeOutOfBounds)
	}
	if merr.Offset != 0 {
		t.Fatalf("offset=%d want 0", merr.Offset)
	}
}

func TestNestedErrorCarriesPath(t *testing.T) {
	// Segment containing an Info whose declared size overruns the segment.
	inner := append(EncodeElementID(IDInfo), EncodeVINT(99)...)
	bad := encElement(IDSegment, inner)
	_, merr := ParseDocument(bad, ParseBudget)
	if merr == nil || merr.Code != CodeOutOfBounds {
		t.Fatalf("got %v want %s", merr, CodeOutOfBounds)
	}
	if len(merr.Path) != 1 || merr.Path[0] != IDSegment {
		t.Fatalf("path=%v want [Segment]", merr.Path)
	}
}

func TestUnknownSizeInsideKnownParentFatal(t *testing.T) {
	inner := encUnknown(IDCluster, nil)
	bad := encElement(IDSegment, inner)
	_, merr := ParseDocument(bad, ParseBudget)
	if merr == nil || merr.Code != CodeUnknownBoundary {
		t.Fatalf("got %v want %s", merr, CodeUnknownBoundary)
	}
}

func TestTrailingBytesAreNotSkipped(t *testing.T) {
	good := encElement(IDEBMLHeader, encUint(IDMuxingApp, 1))
	doc := append(good, 0x00) // zero byte can never start a VINT
	_, merr := ParseDocument(doc, ParseBudget)
	if merr == nil {
		t.Fatal("expected fatal error on trailing byte")
	}
	if merr.Code != CodeIllegalVINT && merr.Code != CodeUnknownBoundary {
		t.Fatalf("unexpected code %s", merr.Code)
	}
}

func TestBudgetExceeded(t *testing.T) {
	// Well-formed nested structure scanned with a deliberately tiny budget;
	// the body read crosses the ceiling before parsing can complete.
	doc := encElement(IDEBMLHeader, encElement(IDMuxingApp, make([]byte, 4096)))
	_, merr := ParseDocument(doc, 32)
	if merr == nil || merr.Code != CodeBudgetExceeded {
		t.Fatalf("got %v want %s", merr, CodeBudgetExceeded)
	}
}

func TestBlockMissingTimecodeIsRecoverable(t *testing.T) {
	// Cluster without a Timecode element, one SimpleBlock.
	block := encElement(IDSimpleBlock, sampleBlock(1, 0, 4))
	cluster := encElement(IDCluster, block)
	doc := mkSegment(cluster)
	d, merr := ParseDocument(doc, ParseBudget)
	if merr != nil {
		t.Fatalf("fatal: %v", merr)
	}
	if len(d.Recovered) != 1 || d.Recovered[0].Code != CodeMissingTimecode {
		t.Fatalf("recovered=%+v", d.Recovered)
	}
	if len(d.Events) != 0 {
		t.Fatalf("block must be isolated, got %d events", len(d.Events))
	}
}

func TestDuplicateBlockMarkedAndRecovered(t *testing.T) {
	blk1 := encElement(IDSimpleBlock, sampleBlock(1, 0, 4))
	blk2 := encElement(IDSimpleBlock, sampleBlock(1, 0, 4))
	cluster := encElement(IDCluster,
		append(encUint(IDTimecode, 100), append(blk1, blk2...)...))
	doc := mkSegment(cluster)
	d, merr := ParseDocument(doc, ParseBudget)
	if merr != nil {
		t.Fatalf("fatal: %v", merr)
	}
	if len(d.Events) != 2 || !d.Events[1].Duplicate {
		t.Fatalf("events=%+v", d.Events)
	}
	if len(d.Recovered) != 1 || d.Recovered[0].Code != CodeDuplicateBlock {
		t.Fatalf("recovered=%+v", d.Recovered)
	}
}

func TestBlockTimestampsAndOffsets(t *testing.T) {
	blk := encElement(IDSimpleBlock, sampleBlock(3, -5, 8))
	cluster := encElement(IDCluster, append(encUint(IDTimecode, 1000), blk...))
	doc := mkSegment(cluster)
	d, merr := ParseDocument(doc, ParseBudget)
	if merr != nil {
		t.Fatalf("fatal: %v", merr)
	}
	if len(d.Events) != 1 {
		t.Fatalf("events=%d", len(d.Events))
	}
	ev := d.Events[0]
	if ev.Track != 3 || ev.RelTC != -5 || ev.AbsTicks != 995 {
		t.Fatalf("event=%+v", ev)
	}
	if ev.Nanos != 995*1_000_000 {
		t.Fatalf("nanos=%d", ev.Nanos)
	}
	if ev.HeaderOff <= 0 || ev.Sequence != 1 {
		t.Fatalf("offset/sequence wrong: %+v", ev)
	}
}

// sampleBlock builds an unlaced Matroska block: track VINT, int16 rel tc,
// flags byte, then frameLen bytes of deterministic PCM.
func sampleBlock(track uint64, rel int16, frameLen int) []byte {
	out := append(EncodeVINT(track),
		byte(rel>>8), byte(rel), 0x80) // keyframe flag
	frame := make([]byte, frameLen)
	for i := range frame {
		frame[i] = byte(i * 7)
	}
	return append(out, frame...)
}
