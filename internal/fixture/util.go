// Package fixture synthesizes all test and demo inputs deterministically. No
// external media files are referenced: every MP4/MOV container and RTP capture
// is generated from an integer seed, so re-running with the same seed produces
// byte-identical inputs and manifests.
package fixture

import (
	"bytes"
	"encoding/binary"
)

// boxWriter accumulates ISO-BMFF boxes with correct nested sizes.
type boxWriter struct {
	buf bytes.Buffer
}

// writeBox writes a container box whose payload is produced by fn.
func (w *boxWriter) writeBox(typ string, fn func(out *bytes.Buffer)) {
	var body bytes.Buffer
	fn(&body)
	hdr := make([]byte, 8)
	binary.BigEndian.PutUint32(hdr, uint32(8+body.Len()))
	copy(hdr[4:], []byte(typ))
	w.buf.Write(hdr)
	w.buf.Write(body.Bytes())
}

func putU32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}

func putU64(v uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, v)
	return b
}

func putU16(v uint16) []byte {
	b := make([]byte, 2)
	binary.BigEndian.PutUint16(b, v)
	return b
}

// rng is a tiny deterministic PRNG (xorshift) so fixtures never depend on the
// global rand source and stay reproducible across Go versions.
type rng struct{ state uint64 }

func newRNG(seed uint64) *rng {
	if seed == 0 {
		seed = 0x9E3779B97F4A7C15
	}
	return &rng{state: seed}
}

func (r *rng) next() uint64 {
	x := r.state
	x ^= x << 13
	x ^= x >> 7
	x ^= x << 17
	r.state = x
	return x
}

// n returns a pseudo-random value in [0,bound).
func (r *rng) n(bound uint64) uint64 {
	if bound == 0 {
		return 0
	}
	return r.next() % bound
}

// bytes fills out with deterministic pseudo-random data.
func (r *rng) bytes(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(r.next())
	}
	return out
}
