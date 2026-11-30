package fragment

import (
	"encoding/binary"
	"unicode/utf8"

	"avcheck/internal/fault"
)

// MaxFragmentBytes bounds how much input one fragment may occupy. Offsets
// and lengths are validated against this bound before any payload read.
const MaxFragmentBytes = 16 << 20

// boxHeader describes one encoded box located inside a byte slice.
type boxHeader struct {
	typ        string
	offset     int64 // absolute offset of the size field
	headerSize int64
	size       int64 // total box size including header
	payload    int64 // absolute offset of the first payload byte
	end        int64 // absolute offset one past the box
}

// walkBoxes iterates the boxes in data[begin:end] and calls fn for each.
// The path slice carries the container type names, outermost first.
func walkBoxes(data []byte, begin, end int64, path []string, fn func(boxHeader, []string) error) error {
	if err := checkRange(begin, end, int64(len(data))); err != nil {
		return err
	}
	for off := begin; off < end; {
		h, err := readHeader(data, off, end)
		if err != nil {
			return err
		}
		if err := fn(h, path); err != nil {
			return err
		}
		off = h.end
	}
	return nil
}

func readHeader(data []byte, off, end int64) (boxHeader, error) {
	if end-off < 8 {
		return boxHeader{}, fault.New(fault.StageParse, fault.ReasonTruncatedBox, off,
			"%d trailing bytes cannot hold a box header", end-off)
	}
	size := int64(binary.BigEndian.Uint32(data[off : off+4]))
	typ := boxTypeString(data[off+4 : off+8])
	headerSize := int64(8)
	switch size {
	case 0:
		size = end - off
	case 1:
		if end-off < 16 {
			return boxHeader{}, fault.New(fault.StageParse, fault.ReasonTruncatedBox, off,
				"%s uses 64-bit size but header is truncated", typ)
		}
		size = int64(binary.BigEndian.Uint64(data[off+8 : off+16]))
		headerSize = 16
	}
	if size < headerSize || size > MaxFragmentBytes {
		if size < headerSize {
			return boxHeader{}, fault.New(fault.StageParse, fault.ReasonTruncatedBox, off,
				"box %s declares size %d below its header size %d", typ, size, headerSize)
		}
		return boxHeader{}, fault.New(fault.StageParse, fault.ReasonLengthOverflow, off,
			"box %s declares size %d above the %d byte fragment limit", typ, size, MaxFragmentBytes)
	}
	if off+size > end {
		return boxHeader{}, fault.New(fault.StageParse, fault.ReasonTruncatedBox, off,
			"box %s declares %d bytes but only %d remain", typ, size, end-off)
	}
	return boxHeader{
		typ:        typ,
		offset:     off,
		headerSize: headerSize,
		size:       size,
		payload:    off + headerSize,
		end:        off + size,
	}, nil
}

// checkRange validates [begin,end) against a buffer of length n.
func checkRange(begin, end, n int64) error {
	if begin < 0 || end < begin || end > n {
		return fault.New(fault.StageParse, fault.ReasonLengthOverflow, begin,
			"range [%d,%d) is outside the %d byte input", begin, end, n)
	}
	return nil
}

func boxTypeString(b []byte) string {
	for _, c := range b {
		if c < 0x20 || c > 0x7e {
			return string([]byte{'?', '?', '?', '?'})
		}
	}
	if !utf8.Valid(b) {
		return "????"
	}
	return string(b)
}

// readU32 reads a big-endian uint32 at off, bounds checked against end.
func readU32(data []byte, off, end int64) (uint32, error) {
	if off < 0 || off+4 > end || off+4 > int64(len(data)) {
		return 0, fault.New(fault.StageParse, fault.ReasonTruncatedBox, off,
			"uint32 field crosses box boundary")
	}
	return binary.BigEndian.Uint32(data[off : off+4]), nil
}

// readU64 reads a big-endian uint64 at off, bounds checked against end.
func readU64(data []byte, off, end int64) (uint64, error) {
	if off < 0 || off+8 > end || off+8 > int64(len(data)) {
		return 0, fault.New(fault.StageParse, fault.ReasonTruncatedBox, off,
			"uint64 field crosses box boundary")
	}
	return binary.BigEndian.Uint64(data[off : off+8]), nil
}

func readU16(data []byte, off, end int64) (uint16, error) {
	if off < 0 || off+2 > end || off+2 > int64(len(data)) {
		return 0, fault.New(fault.StageParse, fault.ReasonTruncatedBox, off,
			"uint16 field crosses box boundary")
	}
	return binary.BigEndian.Uint16(data[off : off+2]), nil
}

func readU8(data []byte, off, end int64) (uint8, error) {
	if off < 0 || off+1 > end || off+1 > int64(len(data)) {
		return 0, fault.New(fault.StageParse, fault.ReasonTruncatedBox, off,
			"byte field crosses box boundary")
	}
	return data[off], nil
}

func fullBoxVersion(data []byte, off, end int64) (uint8, error) {
	if off+4 > end {
		return 0, fault.New(fault.StageParse, fault.ReasonTruncatedBox, off,
			"full box header is truncated")
	}
	return data[off], nil
}

// isContainer reports whether a box type has nested boxes.
func isContainer(typ string) bool {
	switch typ {
	case "moov", "trak", "mdia", "minf", "stbl", "mvex", "moof", "traf", "edts", "dinf", "wave":
		return true
	}
	return false
}
