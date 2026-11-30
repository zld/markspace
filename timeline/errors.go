package timeline

import "fmt"

// Processing stages. Every structured error records the stage that raised it.
const (
	StageParse     = "parse"
	StageTransform = "transform"
	StageManifest  = "manifest"
	StageValidate  = "validate"
)

// MediaError is the single structured error type shared by every subsystem.
// It always carries the affected track, the pipeline stage, the original byte
// offset inside the source artifact and whether scanning may continue.
type MediaError struct {
	Track       string // logical track id, e.g. "video-hi", "rtp-audio-lo"
	Stage       string // one of the Stage* constants
	ByteOffset  int64  // offset in the source file/packet stream; -1 if unknown
	Recoverable bool   // true when later data can still be scanned
	Op          string // short machine-readable operation, e.g. "unwrap"
	Message     string // human-readable detail
}

// Error implements error.
func (e *MediaError) Error() string {
	off := e.ByteOffset
	if off < 0 {
		off = -1
	}
	return fmt.Sprintf("%s/%s error at track=%s offset=%d recoverable=%t: %s",
		e.Stage, e.Op, e.Track, off, e.Recoverable, e.Message)
}

// NewError builds a structured media error.
func NewError(track, stage, op string, offset int64, recoverable bool, format string, args ...any) *MediaError {
	return &MediaError{
		Track:       track,
		Stage:       stage,
		ByteOffset:  offset,
		Recoverable: recoverable,
		Op:          op,
		Message:     fmt.Sprintf(format, args...),
	}
}

// ErrorBag collects structured errors while preserving their order. Recovery
// results never overwrite earlier records: parsing appends, never replaces.
type ErrorBag struct {
	errs []*MediaError
}

// Add appends an error.
func (b *ErrorBag) Add(e *MediaError) {
	if e != nil {
		b.errs = append(b.errs, e)
	}
}

// All returns the collected errors in arrival order.
func (b *ErrorBag) All() []*MediaError { return b.errs }

// Count returns the total number of recorded errors.
func (b *ErrorBag) Count() int { return len(b.errs) }

// RecoverableCount counts errors flagged recoverable.
func (b *ErrorBag) RecoverableCount() int {
	n := 0
	for _, e := range b.errs {
		if e.Recoverable {
			n++
		}
	}
	return n
}

// FatalCount counts non-recoverable errors.
func (b *ErrorBag) FatalCount() int { return b.Count() - b.RecoverableCount() }
