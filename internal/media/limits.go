package media

// Hard safety limits. The system only promises to process inputs within these
// bounds; anything larger is rejected with CodeLimitExceeded rather than
// allocating unbounded memory.
const (
	// MaxSampleBytes bounds a single decoded sample payload.
	MaxSampleBytes = 16 * 1024 * 1024
	// MaxSamplesPerTrack bounds the number of samples materialised per track.
	MaxSamplesPerTrack = 2_000_000
	// MaxReorderWindow bounds the RTP reorder/cache window in packets.
	MaxReorderWindow = 8192
	// MaxTracks bounds the number of tracks in a container.
	MaxTracks = 64
	// MaxPathLen bounds the length of an accepted output path.
	MaxPathLen = 4096
)

// Kind classifies a media track.
type Kind string

const (
	KindVideo Kind = "video"
	KindAudio Kind = "audio"
	KindHint  Kind = "hint"
	KindOther Kind = "other"
)

// ByteRange is a half-open source byte interval [Start,End).
type ByteRange struct {
	Start int64
	End   int64
}

// Len returns the interval length, detecting a negative result.
func (b ByteRange) Len() (int64, bool) {
	if b.End < b.Start {
		return 0, true
	}
	return b.End - b.Start, false
}

// Contains reports whether off falls inside the half-open interval.
func (b ByteRange) Contains(off int64) bool { return off >= b.Start && off < b.End }
