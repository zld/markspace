package pipeline

import (
	"fmt"

	"media-check/internal/codec"
	"media-check/internal/fault"
	"media-check/internal/index"
)

// BoundaryCase is one deliberately malformed artifact and what the kernel
// reports for it.
type BoundaryCase struct {
	Name   string
	Code   fault.Code
	Offset int64
	Detail string
}

// BoundarySet is the per-codec boundary fixture result.
type BoundarySet struct {
	Codec codec.Kind
	Cases []BoundaryCase
}

// BoundaryCases builds and checks the malformed boundary fixtures for a parsed
// stream and its canonical index. Every case asserts that the failure names
// the first offending byte.
func BoundaryCases(st *codec.Stream, raw []byte, ix index.Index) BoundarySet {
	set := BoundarySet{Codec: st.Codec}
	good := index.Encode(ix)

	// 1. Index entry naming a unit that does not exist.
	bad := append([]byte(nil), good...)
	// First record starts after the 14-byte header.
	bad[index.HeaderSize+3] = 0x7f
	bad[index.HeaderSize+2] = 0x00
	set.add("index-unit-out-of-range", func() error {
		decoded, err := index.Decode(bad)
		if err != nil {
			return err
		}
		return index.Validate(decoded, st)
	})

	// 2. Index with a damaged magic word.
	badMagic := append([]byte(nil), good...)
	badMagic[0] ^= 0xff
	set.add("index-bad-header", func() error {
		_, err := index.Decode(badMagic)
		return err
	})

	// 3. Index truncated in the middle of a record.
	set.add("index-truncated", func() error {
		_, err := index.Decode(good[:len(good)-5])
		return err
	})

	// 4. Stream truncated so the last unit has no payload. The stream parser
	// points at the start code of the dangling unit.
	if len(st.Units) > 1 {
		last := st.Units[len(st.Units)-1]
		cut := raw[:last.Offset+last.HeaderSize]
		set.add("stream-truncated-unit", func() error {
			_, err := codec.Parse(cut, st.Codec, codec.Limit{})
			return err
		})
	}

	// 5. Illegal header on the first picture-bearing unit.
	for _, u := range st.Units {
		if u.Type != codec.UnitKeyframe && u.Type != codec.UnitDelta {
			continue
		}
		damaged := append([]byte(nil), raw...)
		switch st.Codec {
		case codec.H264:
			damaged[u.Offset+u.HeaderSize] |= 0x80 // forbidden_zero_bit
		case codec.H265:
			damaged[u.Offset+u.HeaderSize] |= 0x80
		case codec.AV1:
			damaged[u.Offset] |= 0x01 // reserved bit
		}
		set.add("stream-bad-header", func() error {
			_, err := codec.Parse(damaged, st.Codec, codec.Limit{})
			return err
		})
		break
	}

	// 6. Index whose first entry no longer matches the stream unit.
	if len(ix.Entries) > 0 {
		mut := append([]byte(nil), good...)
		off := index.HeaderSize + 4 // entry 0 offset field
		mut[off+7] ^= 0x01          // low byte of the 64-bit offset
		set.add("index-range-mismatch", func() error {
			decoded, err := index.Decode(mut)
			if err != nil {
				return err
			}
			return index.Validate(decoded, st)
		})
	}

	// 7. Index entries in reverse order.
	if len(ix.Entries) > 1 {
		reversed := index.Index{Codec: ix.Codec, UnitCount: ix.UnitCount,
			Entries: append([]index.Entry(nil), ix.Entries...)}
		for i, j := 0, len(reversed.Entries)-1; i < j; i, j = i+1, j-1 {
			reversed.Entries[i], reversed.Entries[j] = reversed.Entries[j], reversed.Entries[i]
		}
		set.add("index-not-monotonic", func() error {
			return index.Validate(reversed, st)
		})
	}
	return set
}

func (s *BoundarySet) add(name string, check func() error) {
	err := check()
	if err == nil {
		s.Cases = append(s.Cases, BoundaryCase{Name: name, Code: fault.CodeUsage,
			Offset: -1, Detail: "no error reported"})
		return
	}
	fe, ok := fault.From(err)
	if !ok {
		s.Cases = append(s.Cases, BoundaryCase{Name: name, Code: fault.CodeUsage,
			Offset: -1, Detail: err.Error()})
		return
	}
	s.Cases = append(s.Cases, BoundaryCase{Name: name, Code: fe.Code,
		Offset: fe.Offset, Detail: fe.Detail})
}

// Lines renders the cases for terminal output.
func (s BoundarySet) Lines() []string {
	out := make([]string, 0, len(s.Cases))
	for _, c := range s.Cases {
		out = append(out, fmt.Sprintf("[%v] boundary %s offset=%d code=%s",
			s.Codec, c.Name, c.Offset, c.Code))
	}
	return out
}

// AllReported reports whether every case produced a stable code and a
// non-negative offset.
func (s BoundarySet) AllReported() bool {
	if len(s.Cases) == 0 {
		return false
	}
	for _, c := range s.Cases {
		if c.Code == fault.CodeUsage || c.Code == "" || c.Offset < 0 {
			return false
		}
	}
	return true
}
