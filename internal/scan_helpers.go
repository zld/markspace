package internal

import (
	"encoding/binary"
	"strconv"
)

// segmentDuration reads the first sample's duration from trun. Only the
// sample_duration-present (0x000100) single-sample layout produced by the
// library is supported; anything else yields 0, which keeps End == Start and
// surfaces as a boundary problem rather than a silent guess.
func segmentDuration(data []byte, seg *SegmentMeta) uint64 {
	pos := seg.Moof.PayloadOffset()
	end := seg.Moof.End()
	trun := findNestedHeader(data, pos, end, "trun")
	if trun < 0 {
		return 0
	}
	// trun payload: version/flags(4) sample_count(4) [data_offset(4)]
	// [first_sample_flags(4)] sample_duration...
	payload := trun
	flags := binary.BigEndian.Uint32(data[payload:payload+4]) & 0x00FFFFFF
	if flags&0x000100 == 0 {
		return 0
	}
	cursor := payload + 8    // past full-box header and sample_count
	if flags&0x000001 != 0 { // data-offset-present
		cursor += 4
	}
	if flags&0x000004 != 0 { // first-sample-flags-present
		cursor += 4
	}
	if cursor+4 > int64(len(data)) {
		return 0
	}
	return uint64(binary.BigEndian.Uint32(data[cursor : cursor+4]))
}

// findNestedHeader locates a child box of the wanted type inside a container
// and returns the child's payload offset, or -1 when absent.
func findNestedHeader(data []byte, from, to int64, want string) int64 {
	pos := from
	for pos+8 <= to {
		size := binary.BigEndian.Uint32(data[pos : pos+4])
		typ := string(data[pos+4 : pos+8])
		if size < 8 || int64(size) > to-pos {
			return -1
		}
		if typ == want {
			return pos + 8
		}
		pos += int64(size)
	}
	return -1
}

func itoa(v uint64) string { return strconv.FormatUint(v, 10) }
