// Package model defines the shared error model and value types used across
// the manifest, media and timeline packages. Every processing failure carries
// an error category plus the originating source and byte/sample offset so that
// results can be re-computed and audited offline.
package model

import (
	"errors"
	"fmt"
)

// ErrorCategory is the stable, machine-readable class of a processing failure.
type ErrorCategory string

const (
	// CatPathTraversal: a manifest reference escapes the manifest directory.
	CatPathTraversal ErrorCategory = "PATH_TRAVERSAL"
	// CatMissingSegment: a referenced media segment file does not exist.
	CatMissingSegment ErrorCategory = "MISSING_SEGMENT"
	// CatInvalidDuration: a declared segment duration is zero/negative or
	// inconsistent with the media timeline.
	CatInvalidDuration ErrorCategory = "INVALID_DURATION"
	// CatMalformedManifest: the HLS/DASH document cannot be parsed.
	CatMalformedManifest ErrorCategory = "MALFORMED_MANIFEST"
	// CatTruncatedMedia: a media segment ends before its declared boxes end.
	CatTruncatedMedia ErrorCategory = "TRUNCATED_MEDIA"
	// CatMalformedMedia: a media segment cannot be parsed at all.
	CatMalformedMedia ErrorCategory = "MALFORMED_MEDIA"
	// CatDiscontinuity: RTP sequence/timestamp continuity cannot be established.
	CatDiscontinuity ErrorCategory = "DISCONTINUITY"
	// CatTimestampWrap: a wrapped timestamp was observed before continuity was
	// proven, so it cannot be expanded deterministically.
	CatTimestampWrap ErrorCategory = "TIMESTAMP_WRAP"
	// CatLateEvent: an event arrived after the watermark window closed.
	CatLateEvent ErrorCategory = "LATE_EVENT"
	// CatCheckpoint: checkpoint persistence or recovery failed.
	CatCheckpoint ErrorCategory = "CHECKPOINT"
	// CatVerification: the final manifest verification failed.
	CatVerification ErrorCategory = "VERIFICATION"
)

// MediaError is the only structured error type produced by the pipeline.
// Source identifies the manifest/segment file; Offset is a byte offset (or -1
// when not applicable); Sample is the sample/RTP index (or -1).
type MediaError struct {
	Category ErrorCategory
	Source   string
	Offset   int64
	Sample   int64
	Segment  int // owning segment index, or -1 when not applicable
	Message  string
}

// Error implements the error interface.
func (e *MediaError) Error() string {
	switch {
	case e.Offset >= 0 && e.Sample >= 0:
		return fmt.Sprintf("%s: %s (source=%s offset=%d sample=%d)",
			e.Category, e.Message, e.Source, e.Offset, e.Sample)
	case e.Offset >= 0:
		return fmt.Sprintf("%s: %s (source=%s offset=%d)",
			e.Category, e.Message, e.Source, e.Offset)
	default:
		return fmt.Sprintf("%s: %s (source=%s)",
			e.Category, e.Message, e.Source)
	}
}

// NewError builds a MediaError with no byte or sample position.
func NewError(cat ErrorCategory, source, msg string) *MediaError {
	return &MediaError{Category: cat, Source: source, Offset: -1, Sample: -1, Segment: -1, Message: msg}
}

// AtOffset annotates the error with a byte offset.
func (e *MediaError) AtOffset(off int64) *MediaError {
	e.Offset = off
	return e
}

// AtSample annotates the error with a sample/RTP index.
func (e *MediaError) AtSample(idx int64) *MediaError {
	e.Sample = idx
	return e
}

// AtSegment annotates the error with its owning segment index.
func (e *MediaError) AtSegment(idx int) *MediaError {
	e.Segment = idx
	return e
}

// AsMediaError extracts a *MediaError from err, or returns nil.
func AsMediaError(err error) *MediaError {
	var me *MediaError
	if errors.As(err, &me) {
		return me
	}
	return nil
}
