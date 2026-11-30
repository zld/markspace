package archive

import (
	"errors"
	"fmt"
)

// Files holds the two input byte streams for one job. Every stage works from
// these bytes rather than from paths, so digesting and scanning see exactly the
// same data.
type Files struct {
	Media []byte
	RTP   []byte
}

// MaxInputBytes bounds each input part; this is a local-file tool and refuses
// to load unbounded data.
const MaxInputBytes = 256 << 20

var ErrBadInput = errors.New("invalid input")

// ValidateInputs enforces the local-file, explicit-format boundary.
func ValidateInputs(f Files) error {
	if len(f.Media) == 0 {
		return fmt.Errorf("%w: media input is empty", ErrBadInput)
	}
	if len(f.RTP) == 0 {
		return fmt.Errorf("%w: rtp input is empty", ErrBadInput)
	}
	if int64(len(f.Media)) > MaxInputBytes || int64(len(f.RTP)) > MaxInputBytes {
		return fmt.Errorf("%w: input exceeds %d bytes", ErrBadInput, MaxInputBytes)
	}
	return nil
}
