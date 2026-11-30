package archive

import (
	"strings"
	"testing"
)

func TestClusterCRC(t *testing.T) {
	f := BuildMedia(21, MediaOptions{Tracks: 1, Clusters: 3, FramesPer: 2, CRCs: true})
	ValidateMedia(ParseMedia(f.Data, "media"))
	// Flip one byte inside the second cluster's payload.
	first := f.FrameAt[2]
	bad := Corrupt(f.Data, []int{first})
	res := ParseMedia(bad, "media")
	ValidateMedia(res)
	clusterFailed := false
	for _, c := range res.Clusters {
		if !c.CRCOK {
			clusterFailed = true
		}
	}
	if !clusterFailed {
		t.Fatal("corruption did not fail a cluster CRC")
	}
	anom := false
	for _, a := range res.Anomalies {
		if a.Code == CodeChecksumMismatch {
			anom = true
			if a.Expected == "" || a.Actual == "" {
				t.Fatal("checksum anomaly must carry expected and actual")
			}
		}
	}
	if !anom {
		t.Fatalf("no checksum anomaly: %v", res.Anomalies)
	}
	// Blocks in the failed cluster are rejected; others remain valid.
	failed := 0
	valid := 0
	for _, b := range res.Blocks {
		if b.Valid {
			valid++
		} else if b.Reason == "checksum" {
			failed++
		}
	}
	if failed != 2 || valid == 0 {
		t.Fatalf("failed=%d valid=%d", failed, valid)
	}
}

func TestUnknownTrackRejected(t *testing.T) {
	// A cluster whose block references track 9 with no TrackEntry.
	f := BuildMedia(2, MediaOptions{Tracks: 1, Clusters: 1, FramesPer: 1, CRCs: false})
	data := append([]byte(nil), f.Data...)
	// Rewrite the track vint byte of the only block from track 1 to track 9.
	at := f.FrameAt[0] - 3 - 1
	data[at] = 0x89
	res := ParseMedia(data, "media")
	var codes []string
	for _, a := range res.Anomalies {
		codes = append(codes, string(a.Code))
	}
	if !strings.Contains(strings.Join(codes, ","), string(CodeBadBlock)) {
		t.Fatalf("unknown track not reported: %v", codes)
	}
}

func TestBlockClockOverflow(t *testing.T) {
	// A cluster timecode near MaxInt64 with a positive relative timecode and a
	// one-nanosecond scale overflows int64 nanoseconds.
	f := BuildMedia(2, MediaOptions{Tracks: 1, Clusters: 1, FramesPer: 1, CRCs: false})
	data := append([]byte(nil), f.Data...)
	// Locate the Timecode element (ID 0xE7 followed by an 8-byte size) and
	// overwrite its 8-byte payload with MaxInt64.
	for i := 0; i+9 < len(data); i++ {
		if data[i] == 0xE7 && data[i+1] == 0x01 && data[i+8] == 0x08 {
			// 1<<61 ticks times the 1 ms default scale overflows int64 ns.
			for k := 0; k < 8; k++ {
				data[i+9+k] = 0
			}
			data[i+9] = 0x20
			break
		}
	}
	// Also set the block's relative timecode to the maximum positive value.
	rel := f.FrameAt[0] - 3
	data[rel] = 0x7F
	data[rel+1] = 0xFF
	res := ParseMedia(data, "media")
	var got []string
	for _, a := range res.Anomalies {
		got = append(got, string(a.Code))
	}
	if !strings.Contains(strings.Join(got, ","), string(CodeClockOverflow)) {
		t.Fatalf("expected clock overflow, got %v", got)
	}
}
