package model

import "math/big"

// All timebase conversions use integer/rational arithmetic only. No floating
// point is ever used, so repeated rescales cannot accumulate rounding error.

var (
	bigMaxInt64  = big.NewInt(0).SetUint64(uint64(1<<63) - 1)
	bigMinInt64  = big.NewInt(0).Neg(bigMaxInt64)
	bigMaxUint64 = new(big.Int).SetUint64(^uint64(0))
)

// Rescale converts value measured in srcTimescale units into dstTimescale
// units using exact rational arithmetic with round-half-up. It returns
// CodeTimescaleOverflow when the result cannot be represented in int64.
// Timescales must be non-zero.
func Rescale(value int64, srcTimescale, dstTimescale uint32) (int64, error) {
	if srcTimescale == 0 || dstTimescale == 0 {
		return 0, NewFault(CodeTimescaleOverflow, StageMapping, 0,
			"zero timescale: src=%d dst=%d", srcTimescale, dstTimescale)
	}
	num := new(big.Int).Mul(big.NewInt(value), big.NewInt(int64(dstTimescale)))
	den := big.NewInt(int64(srcTimescale))
	q, r := new(big.Int).QuoRem(num, den, new(big.Int))
	// round-half-up, preserving sign
	if r.Sign() != 0 {
		twice := new(big.Int).Mul(big.NewInt(2), new(big.Int).Abs(r))
		if twice.Cmp(new(big.Int).Abs(den)) >= 0 {
			if num.Sign() >= 0 {
				q.Add(q, big.NewInt(1))
			} else {
				q.Sub(q, big.NewInt(1))
			}
		}
	}
	if q.Cmp(bigMaxInt64) > 0 || q.Cmp(bigMinInt64) < 0 {
		return 0, NewFault(CodeTimescaleOverflow, StageMapping, 0,
			"rescale overflow: value=%d src=%d dst=%d", value, srcTimescale, dstTimescale)
	}
	return q.Int64(), nil
}

// RescaleUint is the unsigned variant used for durations and DTS values. The
// result is range-checked against uint64.
func RescaleUint(value uint64, srcTimescale, dstTimescale uint32) (uint64, error) {
	if srcTimescale == 0 || dstTimescale == 0 {
		return 0, NewFault(CodeTimescaleOverflow, StageMapping, 0,
			"zero timescale: src=%d dst=%d", srcTimescale, dstTimescale)
	}
	num := new(big.Int).Mul(new(big.Int).SetUint64(value), big.NewInt(int64(dstTimescale)))
	den := big.NewInt(int64(srcTimescale))
	q, r := new(big.Int).QuoRem(num, den, new(big.Int))
	if r.Sign() != 0 {
		twice := new(big.Int).Mul(big.NewInt(2), r)
		if twice.Cmp(den) >= 0 {
			q.Add(q, big.NewInt(1))
		}
	}
	if q.Sign() < 0 || q.Cmp(bigMaxUint64) > 0 {
		return 0, NewFault(CodeTimescaleOverflow, StageMapping, 0,
			"rescale overflow: value=%d src=%d dst=%d", value, srcTimescale, dstTimescale)
	}
	return q.Uint64(), nil
}

// RescaleDuration maps a duration in source ticks to the target timescale and
// additionally guarantees that a non-zero input never maps to zero (the
// result is clamped up to 1), which keeps sample durations monotonic.
func RescaleDuration(duration uint64, srcTimescale, dstTimescale uint32) (uint64, error) {
	out, err := RescaleUint(duration, srcTimescale, dstTimescale)
	if err != nil {
		return 0, err
	}
	if duration > 0 && out == 0 {
		out = 1
	}
	return out, nil
}

// RationalCompare compares a/b with c/d without floating point.
func RationalCompare(a, b, c, d int64) int {
	lhs := big.NewInt(a)
	lhs.Mul(lhs, big.NewInt(d))
	rhs := big.NewInt(c)
	rhs.Mul(rhs, big.NewInt(b))
	return lhs.Cmp(rhs)
}
