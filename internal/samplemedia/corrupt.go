package samplemedia

import (
	"encoding/binary"
)

// Corruption describes an injected fault and the absolute byte offset of the
// first unparseable byte the scanner is expected to report.
type Corruption struct {
	Kind   string // "truncated" | "bad_length"
	Offset int64
	Box    string
}

// TruncateAt cuts the file at the given absolute offset, simulating an
// interrupted transfer. The first unparseable byte is exactly the cut point.
func TruncateAt(data []byte, offset int64) []byte {
	if offset < 0 || offset > int64(len(data)) {
		offset = int64(len(data))
	}
	out := make([]byte, offset)
	copy(out, data[:offset])
	return out
}

// TruncateInsideBox cuts a number of bytes off the tail of a specific box's
// payload, leaving every earlier box (and the box header) intact. The
// returned offset is the first payload byte that no longer exists.
func TruncateInsideBox(art *MP4Artifact, boxType string, cutBytes int) ([]byte, Corruption) {
	for _, bl := range art.Layout {
		if bl.Type != boxType {
			continue
		}
		payloadEnd := bl.Offset + int64(bl.Size)
		cut := int64(cutBytes)
		if cut >= int64(bl.Size)-boxHeaderSize {
			cut = int64(bl.Size) - boxHeaderSize
		}
		newEnd := payloadEnd - cut
		return TruncateAt(art.Bytes, newEnd), Corruption{
			Kind: "truncated", Offset: newEnd, Box: boxType,
		}
	}
	return TruncateAt(art.Bytes, int64(len(art.Bytes))), Corruption{
		Kind: "truncated", Offset: int64(len(art.Bytes)), Box: boxType,
	}
}

// CorruptBoxLength overwrites the declared 32-bit size field of a box with an
// oversized value. The inflated size is kept inside the physical file when
// possible so the scanner classifies the fault as a bad length field
// (overrunning the enclosing container) rather than a physical truncation.
// The offset points at the first byte of the offending length field.
func CorruptBoxLength(art *MP4Artifact, boxType string) ([]byte, Corruption) {
	for _, bl := range art.Layout {
		if bl.Type != boxType {
			continue
		}
		out := make([]byte, len(art.Bytes))
		copy(out, art.Bytes)
		// Aim for a declaration that ends 64 bytes past EOF: unambiguous as a
		// length fault, and nested callers whose parent ends earlier trip the
		// enclosing-box check first.
		newSize := uint32(int64(len(out)) - bl.Offset + 64)
		binary.BigEndian.PutUint32(out[bl.Offset:bl.Offset+4], newSize)
		return out, Corruption{
			Kind: "bad_length", Offset: bl.Offset, Box: boxType,
		}
	}
	return append([]byte(nil), art.Bytes...), Corruption{}
}

// ReplaceBytes overwrites a small region with different content, preserving
// length. It models a same-path content replacement for index change tests.
func ReplaceBytes(data []byte, offset int64, seed uint64) []byte {
	out := make([]byte, len(data))
	copy(out, data)
	patch := filler(seed, 16)
	for i := range patch {
		pos := int(offset) + i
		if pos >= 0 && pos < len(out) {
			out[pos] ^= patch[i]
		}
	}
	return out
}
