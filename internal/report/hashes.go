package report

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"

	"rtrepair/internal/mp4"
)

// fragmentHash hashes the stable identity of a fragment: track, sequence,
// moof offset, base time, sample count and exact start/duration. Media bytes
// are excluded so the hash describes timing and placement deterministically.
func fragmentHash(f mp4.Fragment) string {
	h := sha256.New()
	var buf [8]byte
	put := func(v uint64) {
		binary.LittleEndian.PutUint64(buf[:], v)
		h.Write(buf[:])
	}
	put(uint64(f.TrackID))
	put(uint64(f.Sequence))
	put(uint64(f.MoofOffset))
	put(f.BaseTime)
	put(uint64(f.Samples))
	put(uint64(f.PayloadOffset))
	put(uint64(f.PayloadSize))
	put(uint64(f.Start.Num()))
	put(uint64(f.Start.Den()))
	put(uint64(f.Duration.Num()))
	put(uint64(f.Duration.Den()))
	return hex.EncodeToString(h.Sum(nil))
}
