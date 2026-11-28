package bitstream

// bitWriter is a small MSB-first writer used to fabricate deterministic slice
// and OBU payloads for fixtures. It is not used on the scan path.
type bitWriter struct {
	bits []int
}

func (w *bitWriter) put(n, v int) *bitWriter {
	for i := n - 1; i >= 0; i-- {
		w.bits = append(w.bits, (v>>uint(i))&1)
	}
	return w
}

// ue writes an unsigned Exp-Golomb code.
func (w *bitWriter) ue(v int) *bitWriter {
	x := v + 1
	n := 0
	for t := x; t > 1; t >>= 1 {
		n++
	}
	for i := 0; i < n; i++ {
		w.bits = append(w.bits, 0)
	}
	for i := n; i >= 0; i-- {
		w.bits = append(w.bits, (x>>uint(i))&1)
	}
	return w
}

func (w *bitWriter) bytes() []byte {
	out := make([]byte, (len(w.bits)+7)/8)
	for i, b := range w.bits {
		if b == 1 {
			out[i/8] |= 1 << (7 - uint(i%8))
		}
	}
	return out
}
