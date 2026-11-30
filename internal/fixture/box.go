// Package fixture generates deterministic sample media locally: progressive
// MP4, fragmented MP4, RTP packet streams and subtitle files. Nothing is
// downloaded; every byte is produced from a seed so tests and the demo are
// reproducible across machines.
package fixture

import (
	"encoding/binary"
	"os"
	"path/filepath"
)

// boxWriter accumulates boxes in a byte slice. Sizes are patched after the
// payload is known, which keeps the helpers small and avoids a dependency on
// a writer library for fixtures.
type boxWriter struct {
	buf []byte
}

// start opens a box and returns the index of its size field.
func (w *boxWriter) start(typ string) int {
	at := len(w.buf)
	w.buf = append(w.buf, 0, 0, 0, 0)
	w.buf = append(w.buf, typ...)
	return at
}

// end patches the size of the box opened at at.
func (w *boxWriter) end(at int) {
	size := len(w.buf) - at
	binary.BigEndian.PutUint32(w.buf[at:], uint32(size))
}

// box writes a whole box with payload p.
func (w *boxWriter) box(typ string, p []byte) {
	at := w.start(typ)
	w.buf = append(w.buf, p...)
	w.end(at)
}

// fullBox writes a box with a one-byte version and three-byte flags.
func (w *boxWriter) fullBox(typ string, version uint8, flags uint32, p []byte) {
	at := w.start(typ)
	w.buf = append(w.buf, version, byte(flags>>16), byte(flags>>8), byte(flags))
	w.buf = append(w.buf, p...)
	w.end(at)
}

func u8(v uint8) []byte { return []byte{v} }
func u16(v uint16) []byte {
	b := make([]byte, 2)
	binary.BigEndian.PutUint16(b, v)
	return b
}
func u32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}
func u64(v uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, v)
	return b
}

// cat concatenates byte slices.
func cat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// writeFile writes data to dir/name and returns the path.
func writeFile(dir, name string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return path, nil
}
