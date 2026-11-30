package scan

import (
	"testing"

	"relayctl/internal/fault"
	"relayctl/internal/samplemedia"
)

func TestScanValidFixture(t *testing.T) {
	art := samplemedia.BuildMP4(samplemedia.MP4Spec{Seed: 17, Tracks: 2, PayloadBytes: 128})
	tree, err := Scan(art.Bytes, Limits{})
	if err != nil {
		t.Fatalf("valid fixture rejected: %v", err)
	}
	flat := tree.Flatten()
	wantTypes := map[string]bool{"ftyp": false, "moov": false, "trak": false,
		"stbl": false, "mdat": false, "tkhd": false}
	for _, n := range flat {
		if _, ok := wantTypes[n.Type]; ok {
			wantTypes[n.Type] = true
		}
		if n.Offset < 0 || n.Size < 8 {
			t.Fatalf("implausible node %+v", n)
		}
	}
	for typ, found := range wantTypes {
		if !found {
			t.Errorf("box type %s not scanned", typ)
		}
	}
	if len(tree.Brands) == 0 || tree.Brands[0] != "isom" {
		t.Fatalf("brands = %v", tree.Brands)
	}
	// Scanner and fixture layout must agree on every recorded box.
	layout := map[string]samplemedia.BoxLayout{}
	for _, bl := range art.Layout {
		layout[bl.Type+itoa(bl.Offset)] = bl
	}
	for _, n := range flat {
		bl, ok := layout[n.Type+itoa(n.Offset)]
		if !ok {
			t.Fatalf("scanner box %s@%d absent from layout", n.Type, n.Offset)
		}
		if bl.Size != uint32(n.Size) {
			t.Fatalf("size mismatch on %s: %d vs %d", n.Type, n.Size, bl.Size)
		}
	}
}

func TestScanTruncated(t *testing.T) {
	art := samplemedia.BuildMP4(samplemedia.MP4Spec{Seed: 17, PayloadBytes: 128})
	data, inj := samplemedia.TruncateInsideBox(art, "mdat", 40)
	_, err := Scan(data, Limits{})
	// A payload cut at physical EOF is a truncation fault whose offset is the
	// first missing byte.
	if !fault.Is(err, fault.CodeTruncatedBox) {
		t.Fatalf("want TRUNCATED_BOX, got %v", err)
	}
	fe := fault.As(err)
	if delta := fe.Loc.Offset - inj.Offset; delta < -1 || delta > 1 {
		t.Fatalf("fault offset %d not within 1 byte of injection %d", fe.Loc.Offset, inj.Offset)
	}
}

func TestScanTruncatedHeader(t *testing.T) {
	art := samplemedia.BuildMP4(samplemedia.MP4Spec{Seed: 17})
	// Leave three bytes of the last top-level box header.
	cut := art.Mdat.Offset + 3
	_, err := Scan(samplemedia.TruncateAt(art.Bytes, cut), Limits{})
	fe := fault.As(err)
	if !fault.Is(err, fault.CodeTruncatedBox) {
		t.Fatalf("want TRUNCATED_BOX, got %v", err)
	}
	if delta := fe.Loc.Offset - cut; delta < -1 || delta > 1 {
		t.Fatalf("header truncation offset %d, want %d", fe.Loc.Offset, cut)
	}
}

func TestScanBadLength(t *testing.T) {
	art := samplemedia.BuildMP4(samplemedia.MP4Spec{Seed: 17, PayloadBytes: 128})
	// Corrupt a nested box: its inflated declaration overruns the enclosing
	// stbl/mdia while the physical file stays intact.
	var target samplemedia.BoxLayout
	for _, bl := range art.Layout {
		if bl.Type == "stco" {
			target = bl
		}
	}
	if target.Offset == 0 {
		t.Fatal("fixture has no stco box")
	}
	data, inj := samplemedia.CorruptBoxLength(art, "stco")
	_, err := Scan(data, Limits{})
	if !fault.Is(err, fault.CodeBadLength) {
		t.Fatalf("want BAD_LENGTH_FIELD, got %v", err)
	}
	fe := fault.As(err)
	if fe.Loc.Offset != inj.Offset {
		t.Fatalf("bad-length offset %d, want %d", fe.Loc.Offset, inj.Offset)
	}
	if fe.Loc.Box != "stco" {
		t.Fatalf("fault box = %q", fe.Loc.Box)
	}
}

func TestScanResourceLimits(t *testing.T) {
	art := samplemedia.BuildMP4(samplemedia.MP4Spec{Seed: 17, PayloadBytes: 128})
	huge := int64(1 << 30)

	if _, err := Scan(art.Bytes, Limits{MaxFileBytes: 16, MaxBoxBytes: huge,
		MaxBoxCount: 100, MaxDepth: 16, MaxContainer: 1 << 20}); !fault.Is(err, fault.CodeSizeExceeded) {
		t.Fatalf("file size limit not enforced: %v", err)
	}
	if _, err := Scan(art.Bytes, Limits{MaxFileBytes: huge, MaxBoxBytes: huge,
		MaxBoxCount: 3, MaxDepth: 16, MaxContainer: 1 << 20}); !fault.Is(err, fault.CodeSizeExceeded) {
		t.Fatalf("box count limit not enforced: %v", err)
	}
	if _, err := Scan(art.Bytes, Limits{MaxFileBytes: huge, MaxBoxBytes: huge,
		MaxBoxCount: 1 << 16, MaxDepth: 1, MaxContainer: 1 << 20}); !fault.Is(err, fault.CodeDepthExceeded) {
		t.Fatalf("depth limit not enforced: %v", err)
	}
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	var b []byte
	neg := v < 0
	if neg {
		v = -v
	}
	for v > 0 {
		b = append([]byte{byte('0' + v%10)}, b...)
		v /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}
