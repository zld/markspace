package archive

import (
	"strings"
	"testing"
)

func TestParseIntactMedia(t *testing.T) {
	f := BuildMedia(7, MediaOptions{Tracks: 2, Clusters: 3, FramesPer: 2, CRCs: true, UnknownLast: true})
	res := ParseMedia(f.Data, "media")
	if len(res.Anomalies) != 0 {
		t.Fatalf("unexpected anomalies: %v", res.Anomalies)
	}
	if len(res.Tracks) != 2 {
		t.Fatalf("tracks=%d", len(res.Tracks))
	}
	if len(res.Blocks) != 12 {
		t.Fatalf("blocks=%d", len(res.Blocks))
	}
	if res.UnknownSized == 0 {
		t.Fatal("unknown-size element not reported")
	}
	ValidateMedia(res)
	for _, b := range res.Blocks {
		if !b.Valid {
			t.Fatalf("block at %d invalid: %s", b.Offset, b.Reason)
		}
		if b.TimeNs%1 != 0 {
			t.Fatalf("non-integer nanosecond time %d", b.TimeNs)
		}
	}
	// Two tracks at the same instant must both be present after sorting.
	SortBlocks(res.Blocks)
	if res.Blocks[0].TimeNs != res.Blocks[1].TimeNs || res.Blocks[0].Track == res.Blocks[1].Track {
		t.Fatalf("cross-track ordering wrong: %+v %+v", res.Blocks[0], res.Blocks[1])
	}
}

func TestParseTruncatedBlock(t *testing.T) {
	f := BuildMedia(11, MediaOptions{Tracks: 1, Clusters: 4, FramesPer: 3, CRCs: false})
	cut := Truncate(f.Data, len(f.Data)-20)
	res := ParseMedia(cut, "media")
	ValidateMedia(res)
	var codes []string
	for _, a := range res.Anomalies {
		codes = append(codes, string(a.Code))
		if a.Offset < 0 || a.Offset > int64(len(cut)) {
			t.Fatalf("offset %d outside input", a.Offset)
		}
	}
	joined := strings.Join(codes, ",")
	if !strings.Contains(joined, string(CodeTruncatedBlock)) && !strings.Contains(joined, string(CodeTruncatedHeader)) {
		t.Fatalf("truncation not reported: %v", codes)
	}
	// Complete clusters before the cut must still be readable and valid.
	valid := 0
	for _, b := range res.Blocks {
		if b.Valid {
			valid++
		}
	}
	if valid == 0 {
		t.Fatal("no blocks survived truncation")
	}
}

func TestBadVINTResumesAtNextCluster(t *testing.T) {
	f := BuildMedia(3, MediaOptions{Tracks: 1, Clusters: 3, FramesPer: 2, CRCs: false})
	// Corrupt the first byte of the second cluster's ID so the header is
	// invalid, then verify the parser resumes at the third cluster.
	bad := append([]byte(nil), f.Data...)
	second := f.ClusterAt[1]
	bad[second] = 0x00
	res := ParseMedia(bad, "media")
	found := false
	for _, a := range res.Anomalies {
		if a.Code == CodeBadVINT {
			found = true
			if a.Offset != int64(second) {
				t.Fatalf("bad vint offset=%d want %d", a.Offset, second)
			}
		}
	}
	if !found {
		t.Fatalf("no BAD_VINT anomaly: %v", res.Anomalies)
	}
	if len(res.Clusters) < 2 {
		t.Fatalf("scanner did not resume: clusters=%d", len(res.Clusters))
	}
}

func TestElementTooLargeRejected(t *testing.T) {
	// A track entry declaring a size beyond the limit must not allocate.
	data := []byte{0x1A, 0x45, 0xDF, 0xA3, 0x01, 0x7F, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}
	res := ParseMediaLimit(data, "media", 1024)
	if len(res.Anomalies) == 0 || res.Anomalies[0].Code != CodeElementTooLarge {
		t.Fatalf("expected ELEMENT_TOO_LARGE, got %v", res.Anomalies)
	}
}

func TestUnknownSizeMasterBounded(t *testing.T) {
	f := BuildMedia(5, MediaOptions{Tracks: 1, Clusters: 3, FramesPer: 2, CRCs: false, UnknownLast: true})
	res := ParseMedia(f.Data, "media")
	if res.UnknownSized < 2 {
		t.Fatalf("expected segment and last cluster unknown-size, got %d", res.UnknownSized)
	}
	for _, c := range res.Clusters {
		if c.End > int64(len(f.Data)) {
			t.Fatalf("cluster end %d beyond input %d", c.End, len(f.Data))
		}
	}
}
