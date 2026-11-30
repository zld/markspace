package fixture

import (
	"fmt"
	"path/filepath"
)

// Set names produced by WriteSet.
const (
	NormalName    = "normal.mp4"
	WrapName      = "wrap.mp4"
	BackwardName  = "backward.mp4"
	TruncatedName = "truncated.mov"
	RemuxName     = "remux.mov"
	ReplacedName  = "replaced.mp4"
)

// SetBytes is the total payload for the normal clip. The clip is 0.5 s over
// 15 samples, and each sample becomes one packet carrying 16 bytes of
// RTP/framing overhead, so 3760 payload bytes + 240 overhead = 4000 bytes of
// wire, exactly 64 kbps -- the target used by the documented run command.
const SetBytes int64 = 3760

// sharedClip is the timing spine of the normal fixture: 15 samples of 3000
// ticks in a 90 kHz timebase (exactly 0.5 s), variable durations layered on
// top by wrap and backward variants.
func sharedClip() Opts {
	return Opts{
		Timescale:         90000,
		Duration:          3000,
		Count:             15,
		TotalPayloadBytes: SetBytes,
		FastStart:         true,
	}
}

// Normal returns the baseline VFR fixture. Durations pair up to 6000 ticks
// and the final sample is 3000, summing to 45000 ticks (exactly 0.5 s) across
// 15 samples with four distinct frame durations.
func Normal() Opts {
	o := sharedClip()
	o.Count = 0
	o.Durations = []uint32{
		1500, 4500,
		2000, 4000,
		3000, 3000,
		1500, 4500,
		2500, 3500,
		3000, 3000,
		2000, 4000,
		3000,
	}
	o.TotalPayloadBytes = SetBytes
	return o
}

// Wrap returns a fragmented clip whose 32-bit decode timestamps cross the
// 2^32 boundary with a continuous cadence, so the wrap must be expanded.
func Wrap() Opts {
	o := sharedClip()
	o.Fragmented = true
	o.Wrap = true
	o.WrapBase = 0xFFFFFFFF - 30000 // 10 samples before the boundary
	return o
}

// Backward returns a fragmented clip where a timestamp steps backward without
// a full-period excursion: a forged wrap that must be rejected.
func Backward() Opts {
	o := sharedClip()
	o.Fragmented = true
	o.WrapBase = 90000
	o.Backward = true
	o.BackwardAt = 7
	o.BackwardDelta = 6000
	return o
}

// Truncated returns a static clip whose mdat is cut short, so payload reads
// fail after the sample map is known.
func Truncated() Opts {
	o := sharedClip()
	o.Durations = []uint32{3000, 3000, 3000, 3000, 3000, 3000, 3000, 3000}
	o.TruncateAt = 1024
	return o
}

// Remux returns the normal content with moov first and interleaved padding,
// so offsets move while payload bytes and timing stay identical.
func Remux() Opts {
	o := Normal()
	o.FastStart = true
	o.InterleavePads = true
	return o
}

// Replaced returns the normal timing with different payload bytes: content
// changes while the file shape stays comparable.
func Replaced() Opts {
	o := Normal()
	o.Payload = nil
	o.TotalPayloadBytes = SetBytes
	out := make([][]byte, len(o.Durations))
	for i := range out {
		n := int(SetBytes)/len(o.Durations) + 1
		out[i] = PayloadFor(9, i, n) // different track seed -> different bytes
	}
	o.Payload = out
	return o
}

// WriteSet materializes the full fixture set under dir and returns the paths.
func WriteSet(dir string) ([]string, error) {
	specs := []struct {
		name string
		o    Opts
	}{
		{NormalName, Normal()},
		{WrapName, Wrap()},
		{BackwardName, Backward()},
		{TruncatedName, Truncated()},
		{RemuxName, Remux()},
		{ReplacedName, Replaced()},
	}
	var written []string
	for _, s := range specs {
		p := filepath.Join(dir, s.name)
		if err := Write(p, s.o); err != nil {
			return written, fmt.Errorf("fixture %s: %w", s.name, err)
		}
		written = append(written, p)
	}
	return written, nil
}
