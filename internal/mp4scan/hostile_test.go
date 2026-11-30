package mp4scan

import (
	"bytes"
	"encoding/binary"
	"testing"

	"mediakernel/internal/fault"
)

// TestHostileHeadersMustNotPanic feeds malformed box headers and confirms the
// scanner returns a structured fault at a valid offset instead of panicking
// or reading out of bounds.
func TestHostileHeadersMustNotPanic(t *testing.T) {
	cases := map[string][]byte{
		"zero-length-fragment": {0, 0, 0, 8, 'm', 'd', 'a', 't'},
		"size-smaller-than-8":  append([]byte{0, 0, 0, 4}, []byte("mdat")...),
		"huge-32bit-size":      binary.BigEndian.AppendUint32([]byte("free"), 0xfffffff0),
		"largesize-truncated":  append(append([]byte{0, 0, 0, 1}, []byte("mdat")...), 0, 0),
		"garbage-bytes":        bytes.Repeat([]byte{0xff}, 64),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Scan(bytes.NewReader(raw))
			fe := fault.Root(err)
			if fe == nil {
				t.Fatal("expected a fault for hostile input")
			}
			if fe.Offset < 0 || fe.Offset > int64(len(raw)) {
				t.Fatalf("offset %d outside file [0,%d]", fe.Offset, len(raw))
			}
		})
	}
}

// TestValidBoxWithZeroSizeExtendsToEOF exercises the size==0 convention
// without allowing an over-read past the real file end.
func TestValidBoxWithZeroSizeExtendsToEOF(t *testing.T) {
	// A free box declaring size 0 should be treated as reaching EOF, not as a
	// negative or unbounded allocation.
	raw := append(append([]byte{0, 0, 0, 0}, []byte("free")...), 1, 2, 3)
	_, err := Scan(bytes.NewReader(raw))
	// No trak means a fault is expected, but it must be a structured one with
	// an in-range offset — never a panic.
	fe := fault.Root(err)
	if fe == nil || fe.Offset < 0 || fe.Offset > int64(len(raw)) {
		t.Fatalf("unexpected error shape: %+v", err)
	}
}
