package fixture

import "encoding/binary"

// walkBoxes is a self-contained, trusted boundary scan used only by the
// generator. It deliberately duplicates the library's box-header logic rather
// than importing mediapack/internal, which would create an import cycle
// (fixtures are consumed by the internal demo runner).
func walkBoxes(data []byte) []struct {
	Type   string
	Offset int64
	Size   uint64
} {
	var boxes []struct {
		Type   string
		Offset int64
		Size   uint64
	}
	pos := int64(0)
	n := int64(len(data))
	for pos < n {
		size := uint64(binary.BigEndian.Uint32(data[pos : pos+4]))
		hdrSize := uint64(8)
		if size == 1 {
			size = binary.BigEndian.Uint64(data[pos+8 : pos+16])
			hdrSize = 16
		} else if size == 0 {
			size = uint64(n - pos)
		}
		boxes = append(boxes, struct {
			Type   string
			Offset int64
			Size   uint64
		}{string(data[pos+4 : pos+8]), pos, size})
		_ = hdrSize
		pos += int64(size)
	}
	return boxes
}

// locateMoof / locateMdat return the file offset of the named top-level box.
func locateMoof(data []byte) int64 { return locateBox(data, "moof") }
func locateMdat(data []byte) int64 { return locateBox(data, "mdat") }

func locateBox(data []byte, typ string) int64 {
	for _, b := range walkBoxes(data) {
		if b.Type == typ {
			return b.Offset
		}
	}
	return -1
}

// payloadOf extracts the mdat payload bytes of a well-formed segment.
func payloadOf(data []byte) []byte {
	for _, b := range walkBoxes(data) {
		if b.Type != "mdat" {
			continue
		}
		start := b.Offset + 8
		return data[start : b.Offset+int64(b.Size)]
	}
	panic("fixture: mdat absent")
}

// payloadDuration reads the first sample_duration from trun. The generated
// trun always carries one sample with sample-duration present (flag 0x000100),
// preceded by a 4-byte full-box header and two fixed uint32 fields.
func payloadDuration(s *SegmentFile) uint32 {
	data := s.Data
	var moofOff, moofSize int64
	for _, b := range walkBoxes(data) {
		if b.Type == "moof" {
			moofOff, moofSize = b.Offset, int64(b.Size)
		}
	}
	if moofSize == 0 {
		panic("fixture: moof absent")
	}
	trunPayload := findNested(data, moofOff+8, moofOff+moofSize, "trun")
	if trunPayload < 0 {
		panic("fixture: trun absent")
	}
	// full-box header (4) + sample_count(4) + data_offset(4) -> sample duration
	return binary.BigEndian.Uint32(data[trunPayload+8 : trunPayload+12])
}

// findNested recursively searches container boxes within [from,to) and
// returns the payload offset of the first box of the wanted type.
func findNested(data []byte, from, to int64, want string) int64 {
	pos := from
	for pos+8 <= to {
		size := int64(binary.BigEndian.Uint32(data[pos : pos+4]))
		typ := string(data[pos+4 : pos+8])
		if size < 8 || pos+size > to {
			return -1
		}
		if typ == want {
			return pos + 8
		}
		if found := findNested(data, pos+8, pos+size, want); found >= 0 {
			return found
		}
		pos += size
	}
	return -1
}
