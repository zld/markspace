package timeline

// Unwrapper expands a modular counter (RTP 32-bit timestamps, 16-bit sequence
// numbers, ...) into a monotonic 64-bit stream. A wrap is accepted only when
// the continuation is unique: if two candidate cycles are equally close the
// jump is ambiguous and a structured time-base error is returned instead of a
// silent shift.
type Unwrapper struct {
	bits    uint
	modulus int64
	half    int64
	last    int64
	have    bool
}

// NewUnwrapper creates an unwrapper for a counter of 1..63 bits.
func NewUnwrapper(bits uint) (*Unwrapper, error) {
	if bits == 0 || bits > 63 {
		return nil, NewError("", StageParse, "unwrap", -1, false,
			"unwrap bit width %d out of range 1..63", bits)
	}
	mod := int64(1) << bits
	return &Unwrapper{bits: bits, modulus: mod, half: mod / 2}, nil
}

// Next feeds one raw modular value and returns its unwrapped value. The very
// first value anchors the stream at its raw magnitude. Equally-distant wrap
// candidates produce a recoverable MediaError and leave the state untouched so
// later samples can re-anchor the stream.
func (u *Unwrapper) Next(raw uint64, track string, offset int64) (int64, error) {
	r := int64(raw)
	if !u.have {
		u.last = r
		u.have = true
		return r, nil
	}
	// Nearest-cycle continuation: the correct unwrapped value lies within
	// half a modulus of the previous value.
	delta := r - (u.last % u.modulus)
	if delta > u.half {
		delta -= u.modulus
	} else if delta < -u.half {
		delta += u.modulus
	}
	// delta == ±half is exactly equidistant between two cycles.
	if delta == u.half || delta == -u.half {
		return 0, NewError(track, StageParse, "unwrap", offset, true,
			"ambiguous modular jump: raw=%d last=%d bits=%d", raw, u.last, u.bits)
	}
	u.last += delta
	return u.last, nil
}

// Reset re-anchors the stream at raw without recording an error.
func (u *Unwrapper) Reset(raw uint64) {
	u.last = int64(raw)
	u.have = true
}

// Last reports the most recent accepted unwrapped value.
func (u *Unwrapper) Last() (int64, bool) { return u.last, u.have }
