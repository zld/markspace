// Package fingerprint derives stable, content-defined identities for
// sample blocks. A fingerprint binds the PCM format (rate, channel
// layout, bit depth) to the exact sample bytes, so two blocks are only
// identical when every format field and every byte match. The digest
// is fixed to SHA-256.
package fingerprint

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"mediavault/internal/index"
)

// Stable error codes.
const (
	ErrEmptyBlock     = "FP_EMPTY_BLOCK"
	ErrFormatMismatch = "FP_FORMAT_MISMATCH"
)

// Fingerprint is the stable identity of one block.
type Fingerprint struct {
	SHA256        string
	SampleRate    uint32
	Channels      uint16
	BitsPerSample uint16
	FrameSize     int
	Bytes         int
}

// Hash binds format metadata and sample bytes into one SHA-256
// digest. The digest is over the raw sample bytes (the same bytes that
// get archived and verified on recovery), while the format fields are
// carried alongside it and enforced by Equal/CheckCompatibility, so
// two blocks are deduplicated only when format AND bytes match.
func Hash(f index.Format, payload []byte) (Fingerprint, error) {
	if len(payload) == 0 {
		return Fingerprint{}, errors.New(ErrEmptyBlock + ": no sample bytes to hash")
	}
	sum := sha256.Sum256(payload)
	return Fingerprint{
		SHA256:        hex.EncodeToString(sum[:]),
		SampleRate:    f.SampleRate,
		Channels:      f.Channels,
		BitsPerSample: f.BitsPerSample,
		FrameSize:     f.FrameSize,
		Bytes:         len(payload),
	}, nil
}

// Equal reports whether two blocks are the same material: identical
// format metadata, identical digest and identical byte length.
func Equal(a, b Fingerprint) bool {
	return a.SHA256 == b.SHA256 &&
		a.SampleRate == b.SampleRate &&
		a.Channels == b.Channels &&
		a.BitsPerSample == b.BitsPerSample &&
		a.FrameSize == b.FrameSize &&
		a.Bytes == b.Bytes
}

// CheckCompatibility rejects blocks whose format differs from the
// reference layout, returning a code the pipeline can record.
func CheckCompatibility(reference, candidate index.Format) error {
	if reference != candidate {
		return fmt.Errorf("%s: reference %+v candidate %+v", ErrFormatMismatch, reference, candidate)
	}
	return nil
}
