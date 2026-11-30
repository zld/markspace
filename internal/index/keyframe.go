// Package index validates a keyframe index against a parsed stream.
//
// The index is a compact binary artifact:
//
//	magic "MCIX" (4) | version u8 | codec u8 | unit_count u32 | entry_count u32
//	then entry_count records of: unit_index u32 | offset u64 | size u64
//
// Every consistency failure names the byte offset of the offending record, so
// an operator can trace a bad artifact back to the input byte that caused it.
package index

import (
	"encoding/binary"
	"fmt"

	"media-check/internal/codec"
	"media-check/internal/fault"
)

// Magic identifies the index artifact.
var Magic = [4]byte{'M', 'C', 'I', 'X'}

// Version is the only accepted index version.
const Version = 1

// HeaderSize is the fixed header length in bytes.
const HeaderSize = 14

// Entry is one keyframe index record.
type Entry struct {
	UnitIndex uint32
	Offset    uint64
	Size      uint64
}

// RecordSize is the encoded size of one entry.
const RecordSize = 20

// Index is a decoded keyframe index.
type Index struct {
	Codec     codec.Kind
	UnitCount uint32
	Entries   []Entry
}

// Encode serializes an index. It is used to build fixture artifacts.
func Encode(ix Index) []byte {
	buf := make([]byte, HeaderSize+RecordSize*len(ix.Entries))
	copy(buf[0:4], Magic[:])
	buf[4] = Version
	buf[5] = byte(ix.Codec)
	binary.BigEndian.PutUint32(buf[6:], ix.UnitCount)
	binary.BigEndian.PutUint32(buf[10:], uint32(len(ix.Entries)))
	off := HeaderSize
	for _, e := range ix.Entries {
		binary.BigEndian.PutUint32(buf[off:], e.UnitIndex)
		binary.BigEndian.PutUint64(buf[off+4:], e.Offset)
		binary.BigEndian.PutUint64(buf[off+12:], e.Size)
		off += RecordSize
	}
	return buf
}

// Build derives the canonical index for a parsed stream: every keyframe unit,
// in stream order, with its exact byte range.
func Build(st *codec.Stream) Index {
	ix := Index{Codec: st.Codec, UnitCount: uint32(len(st.Units))}
	for _, u := range st.Units {
		if u.Keyframe {
			ix.Entries = append(ix.Entries, Entry{
				UnitIndex: uint32(u.Index), Offset: uint64(u.Offset), Size: uint64(u.Size),
			})
		}
	}
	return ix
}

// Decode parses an index artifact without checking it against a stream.
func Decode(data []byte) (Index, error) {
	var ix Index
	if len(data) == 0 {
		return ix, fault.New(fault.CodeIndexEmpty, 0, "empty index")
	}
	if len(data) < HeaderSize {
		return ix, fault.New(fault.CodeIndexBadHeader, int64(len(data)),
			"header needs %d bytes, have %d", HeaderSize, len(data))
	}
	if [4]byte(data[0:4]) != Magic {
		return ix, fault.New(fault.CodeIndexBadHeader, 0, "bad magic %q", data[:4])
	}
	if v := data[4]; v != Version {
		return ix, fault.New(fault.CodeIndexBadHeader, 4, "index version %d, want %d", v, Version)
	}
	ix.Codec = codec.Kind(data[5])
	ix.UnitCount = binary.BigEndian.Uint32(data[6:])
	count := binary.BigEndian.Uint32(data[10:])
	if count == 0 {
		return ix, fault.New(fault.CodeIndexEmpty, 10, "index has no entries")
	}
	want := int64(HeaderSize) + int64(count)*RecordSize
	if int64(len(data)) < want {
		return ix, fault.New(fault.CodeIndexBadHeader, int64(len(data)),
			"%d entries need %d bytes, have %d", count, want, len(data))
	}
	if int64(len(data)) > want {
		return ix, fault.New(fault.CodeIndexBadHeader, want,
			"%d trailing bytes after last entry", int64(len(data))-want)
	}
	off := HeaderSize
	for i := uint32(0); i < count; i++ {
		ix.Entries = append(ix.Entries, Entry{
			UnitIndex: binary.BigEndian.Uint32(data[off:]),
			Offset:    binary.BigEndian.Uint64(data[off+4:]),
			Size:      binary.BigEndian.Uint64(data[off+12:]),
		})
		off += RecordSize
	}
	return ix, nil
}

// Validate checks the index against the parsed stream. Every failure carries
// the absolute offset in the index artifact of the record at fault.
func Validate(ix Index, st *codec.Stream) error {
	if ix.Codec != st.Codec {
		return fault.New(fault.CodeIndexBadHeader, 5, "index codec %v for %v stream", ix.Codec, st.Codec)
	}
	if int(ix.UnitCount) != len(st.Units) {
		return fault.New(fault.CodeIndexBadHeader, 6,
			"index declares %d units, stream has %d", ix.UnitCount, len(st.Units))
	}
	if len(ix.Entries) == 0 {
		return fault.New(fault.CodeIndexEmpty, 10, "index has no entries")
	}
	seen := make(map[uint32]bool, len(ix.Entries))
	var prevEnd uint64
	for i, e := range ix.Entries {
		rec := int64(HeaderSize + i*RecordSize)
		if e.UnitIndex >= ix.UnitCount {
			return fault.New(fault.CodeIndexOutOfRange, rec,
				"entry %d unit index %d >= unit count %d", i, e.UnitIndex, ix.UnitCount)
		}
		if seen[e.UnitIndex] {
			return fault.New(fault.CodeIndexDuplicate, rec, "entry %d repeats unit %d", i, e.UnitIndex)
		}
		seen[e.UnitIndex] = true
		unit := st.Units[e.UnitIndex]
		if e.Offset+e.Size > uint64(st.Size) {
			return fault.New(fault.CodeIndexOutOfRange, rec+4,
				"entry %d range [%d,%d) exceeds stream size %d",
				i, e.Offset, e.Offset+e.Size, st.Size)
		}
		if uint64(unit.Offset) != e.Offset || uint64(unit.Size) != e.Size {
			return fault.New(fault.CodeIndexOutOfRange, rec+4,
				"entry %d range [%d,%d) does not match unit %d [%d,%d)",
				i, e.Offset, e.Offset+e.Size, e.UnitIndex, unit.Offset, unit.Offset+unit.Size)
		}
		if !unit.Keyframe {
			return fault.New(fault.CodeIndexNotKeyframe, rec,
				"entry %d points at unit %d (%v)", i, e.UnitIndex, unit.Type)
		}
		if i > 0 && e.Offset <= prevEnd {
			return fault.New(fault.CodeIndexNotMonotonic, rec,
				"entry %d offset %d does not follow previous end %d", i, e.Offset, prevEnd)
		}
		prevEnd = e.Offset + e.Size
	}
	// Completeness: every keyframe in the stream must be indexed. The offset
	// reported is the first byte of the index entry list, since the defect is
	// an omission rather than a bad record.
	for _, u := range st.Units {
		if u.Keyframe && !seen[uint32(u.Index)] {
			return fault.New(fault.CodeIndexOutOfRange, HeaderSize,
				"stream keyframe unit %d at offset %d is missing from index", u.Index, u.Offset)
		}
	}
	return nil
}

// String summarizes an index for terminal output.
func (ix Index) String() string {
	return fmt.Sprintf("%v entries=%d units=%d", ix.Codec, len(ix.Entries), ix.UnitCount)
}
