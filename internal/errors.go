package internal

import "fmt"

// Interval is a half-open input interval [From, To). It is carried in every
// fault record so the failing input range can be located without re-reading.
type Interval struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

// String renders the interval for one-line diagnostics.
func (i Interval) String() string { return fmt.Sprintf("[%d,%d)", i.From, i.To) }

// ErrorModelVersion is bumped whenever the fault record schema or the set of
// error codes changes. Manifests persist the version that produced them so
// older indexes can be distinguished from current ones.
const ErrorModelVersion = "1.0.0"

// ErrorCode is the stable, machine-readable identifier of a fault.
type ErrorCode string

const (
	// ErrTruncatedBox: a box header declares a size that runs past EOF or past
	// its containing box.
	ErrTruncatedBox ErrorCode = "TRUNCATED_BOX"
	// ErrMissingBox: a required box (ftyp/moof/mdat/tfdt/mfhd ...) is absent.
	ErrMissingBox ErrorCode = "MISSING_BOX"
	// ErrSequenceGap: mfhd sequence numbers skip one or more values.
	ErrSequenceGap ErrorCode = "MFHD_GAP"
	// ErrSequenceDuplicate: the same mfhd sequence number appears twice.
	ErrSequenceDuplicate ErrorCode = "MFHD_DUPLICATE"
	// ErrTfdtBackstep: baseMediaDecodeTime does not advance within a track.
	ErrTfdtBackstep ErrorCode = "TFDT_BACKSTEP"
	// ErrChecksum: the segment payload checksum does not match the sidecar.
	ErrChecksum ErrorCode = "CHECKSUM_MISMATCH"
	// ErrBoundary: cross-representation boundaries exceed the tolerance.
	ErrBoundary ErrorCode = "BOUNDARY_MISMATCH"
	// ErrCacheStale: a cached/indexed entry points at replaced content.
	ErrCacheStale ErrorCode = "CACHE_STALE"
	// ErrUnsupported: an encapsulation variant the library does not handle.
	ErrUnsupported ErrorCode = "UNSUPPORTED"
)

// TraceError carries every coordinate needed to locate a fault without
// re-reading the input: source file, byte offset, representation and the
// failing input interval. It implements the standard error interface.
type TraceError struct {
	Code           ErrorCode `json:"code"`
	File           string    `json:"file"`
	Representation string    `json:"representation"`
	Offset         int64     `json:"offset"`
	Interval       Interval  `json:"interval"`
	Detail         string    `json:"detail"`
}

// Error renders a single-line, greppable diagnostic.
func (e *TraceError) Error() string {
	return fmt.Sprintf("%s %s rep=%s offset=%d interval=%s: %s",
		e.Code, e.File, e.Representation, e.Offset, e.Interval, e.Detail)
}

// Is lets errors.Is match on the stable code rather than on pointers.
func (e *TraceError) Is(target error) bool {
	t, ok := target.(*TraceError)
	return ok && t.Code == e.Code
}

// NewTraceError builds a TraceError; the functional options keep call sites
// short while every coordinate stays explicit.
func NewTraceError(code ErrorCode, detail string, opts ...TraceOpt) *TraceError {
	e := &TraceError{Code: code, Detail: detail, Offset: -1}
	for _, o := range opts {
		o(e)
	}
	return e
}

// TraceOpt configures a TraceError at the call site.
type TraceOpt func(*TraceError)

func WithFile(file string) TraceOpt     { return func(e *TraceError) { e.File = file } }
func WithRep(rep string) TraceOpt       { return func(e *TraceError) { e.Representation = rep } }
func WithOffset(off int64) TraceOpt     { return func(e *TraceError) { e.Offset = off } }
func WithInterval(iv Interval) TraceOpt { return func(e *TraceError) { e.Interval = iv } }
