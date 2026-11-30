package clock

import (
	"errors"
	"fmt"
)

// Stage identifies the processing phase in which an error happened, so a
// failure stays locatable across parsing, indexing, migration and planning.
type Stage string

const (
	StageTimeline Stage = "timeline"
	StageParse    Stage = "parse"
	StageIndex    Stage = "index"
	StageManifest Stage = "manifest"
	StageMigrate  Stage = "migrate"
	StagePlan     Stage = "plan"
	StageVerify   Stage = "verify"
)

// ErrNotFound is reported when a requested keyframe or sample does not exist.
var ErrNotFound = errors.New("not found")

// Error carries the track, byte offset and stage for a failure. Offset is
// the absolute byte offset of the offending data (0 when not applicable);
// Op names the operation inside the stage.
type Error struct {
	TrackID uint32
	Offset  int64
	Stage   Stage
	Op      string
	Err     error
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("stage=%s op=%s track=%d offset=%d", e.Stage, e.Op, e.TrackID, e.Offset)
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

// Unwrap exposes the cause so errors.Is/As keep working.
func (e *Error) Unwrap() error { return e.Err }

// Wrap builds a *Error. A nil cause is treated as an empty detail.
func Wrap(trackID uint32, offset int64, stage Stage, op string, err error) error {
	return &Error{TrackID: trackID, Offset: offset, Stage: stage, Op: op, Err: err}
}

// WithOffset attaches a byte offset to an existing error while preserving
// any *Error already present (the weakest missing field wins).
func WithOffset(err error, offset int64) error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		clone := *e
		if clone.Offset == 0 {
			clone.Offset = offset
		}
		return &clone
	}
	return &Error{Offset: offset, Err: err}
}

// Fields extracts the locatable fields from err for structured reporting.
// It returns zero values for fields the error does not carry.
func Fields(err error) (trackID uint32, offset int64, stage Stage, ok bool) {
	var e *Error
	if !errors.As(err, &e) {
		return 0, 0, "", false
	}
	return e.TrackID, e.Offset, e.Stage, true
}
