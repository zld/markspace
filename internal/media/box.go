// Package media contains a small deterministic MP4 writer used to produce
// fixtures for the parsers. It writes real box structures so the reader is
// exercised end to end; no external media is referenced.
package media

import (
	"bytes"
	"encoding/binary"
	"io"
)

// Box is a generic box built by the writer. A container box carries
// Children; a leaf box carries Payload.
type Box struct {
	Type     string
	Payload  []byte
	Children []*Box
}

// NewBox creates an empty box with the given 4CC type.
func NewBox(typ string) *Box { return &Box{Type: typ} }

// Add appends child boxes and returns the receiver.
func (b *Box) Add(children ...*Box) *Box {
	for _, c := range children {
		if c != nil {
			b.Children = append(b.Children, c)
		}
	}
	return b
}

// Bytes serializes the box and its children.
func (b *Box) Bytes() []byte {
	payload := b.Payload
	if len(b.Children) > 0 {
		var buf bytes.Buffer
		for _, c := range b.Children {
			buf.Write(c.Bytes())
		}
		payload = append(append([]byte{}, payload...), buf.Bytes()...)
	}
	out := make([]byte, 8, 8+len(payload))
	binary.BigEndian.PutUint32(out, uint32(8+len(payload)))
	copy(out[4:], []byte(b.Type))
	return append(out, payload...)
}

// FullBox creates a full box whose payload starts with version and flags.
func FullBox(typ string, version uint8, flags uint32, payload []byte) *Box {
	prefix := []byte{version, byte(flags >> 16), byte(flags >> 8), byte(flags)}
	return &Box{Type: typ, Payload: append(prefix, payload...)}
}

// Container creates a plain container box.
func Container(typ string) *Box { return &Box{Type: typ} }

// U8 encodes a uint8.
func U8(v uint8) []byte { return []byte{v} }

// U16 encodes a big-endian uint16.
func U16(v uint16) []byte {
	b := make([]byte, 2)
	binary.BigEndian.PutUint16(b, v)
	return b
}

// U32 encodes a big-endian uint32.
func U32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}

// U64 encodes a big-endian uint64.
func U64(v uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, v)
	return b
}

// Concat joins byte slices.
func Concat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// WriteTo writes the box to w.
func (b *Box) WriteTo(w io.Writer) (int64, error) {
	n, err := w.Write(b.Bytes())
	return int64(n), err
}
