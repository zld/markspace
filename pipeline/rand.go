// Package pipeline generates deterministic sample fixtures and drives the
// manifest -> timeline -> media -> checkpoint processing kernel.
package pipeline

// lcg is a small deterministic pseudo-random source so every fixture for a
// given seed is byte-identical across machines and reruns.
type lcg struct {
	state uint64
}

func newLCG(seed int64) *lcg {
	return &lcg{state: uint64(seed)*2862933555777941757 + 3037000493}
}

func (r *lcg) next() uint64 {
	// Numerical Recipes constants.
	r.state = r.state*6364136223846793005 + 1442695040888963407
	return r.state
}

func (r *lcg) intn(n int) int {
	if n <= 0 {
		return 0
	}
	return int(r.next() % uint64(n))
}

// byteFill writes deterministic pseudo-random bytes, with an optional silent
// (all-zero) run.
func (r *lcg) byteFill(n int, silent bool) []byte {
	b := make([]byte, n)
	if silent {
		return b
	}
	for i := range b {
		b[i] = byte(1 + r.intn(250)) // avoid zero so content is never "silent"
	}
	return b
}
