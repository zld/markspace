// Package model defines the shared error model: structured processing errors
// that carry the input byte offset and pipeline stage, and the anomaly
// entries recorded in the versioned manifest.
package model

import "fmt"

// Stage identifies the pipeline phase that produced an error or anomaly.
type Stage string

const (
	StageIngest    Stage = "ingest"
	StageReorder   Stage = "reorder"
	StageClock     Stage = "clock"
	StageBoundary  Stage = "boundary"
	StageRTCP      Stage = "rtcp"
	StageLedger    Stage = "ledger"
	StageMigrate   Stage = "migrate"
	StageRecover   Stage = "recover"
	StageContainer Stage = "container"
)

// Anomaly types are stable string codes stored in manifests; never renumber
// or rename existing values, only add new ones.
type AnomalyType string

const (
	AnomalyGap          AnomalyType = "packet_gap"          // missing sequence numbers at window close
	AnomalyDuplicate    AnomalyType = "duplicate_packet"    // repeated sequence number, counted once
	AnomalyTruncated    AnomalyType = "truncated_packet"    // declared length exceeds buffered bytes
	AnomalyChecksum     AnomalyType = "checksum_mismatch"   // per-record CRC failed
	AnomalyWrap         AnomalyType = "clock_wraparound"    // RTP timestamp/sequence wraparound expanded
	AnomalySourceSwitch AnomalyType = "source_switch"       // new epoch started by source change
	AnomalyRTCPMapping  AnomalyType = "rtcp_mapping_failed" // RTCP report could not map to a track
	AnomalyOverflow     AnomalyType = "tick_overflow"       // expansion exceeded the media tick range
	AnomalyLoss         AnomalyType = "loss_unrecovered"    // loss recorded, never fabricated as recovered
)

// Error is the structured error returned by every pipeline stage. Offset is
// the raw byte offset of the offending input record (-1 when not tied to one).
type Error struct {
	Stage  Stage
	Offset int64
	Msg    string
	Cause  error
}

func (e *Error) Error() string {
	if e.Offset >= 0 {
		return fmt.Sprintf("%s error at input offset %d: %s", e.Stage, e.Offset, e.Msg)
	}
	return fmt.Sprintf("%s error: %s", e.Stage, e.Msg)
}

func (e *Error) Unwrap() error { return e.Cause }

// NewError builds a structured stage error without an input offset.
func NewError(stage Stage, msg string, cause error) *Error {
	return &Error{Stage: stage, Offset: -1, Msg: msg, Cause: cause}
}

// NewOffsetError builds a structured stage error pinned to a raw byte offset.
func NewOffsetError(stage Stage, offset int64, msg string, cause error) *Error {
	return &Error{Stage: stage, Offset: offset, Msg: msg, Cause: cause}
}

// Anomaly is one traceable entry in the manifest. Anomalies are scoped to an
// input interval [OffsetStart, OffsetEnd) in raw stream bytes.
type Anomaly struct {
	ID          string      `json:"id"`
	TrackID     uint32      `json:"track_id"`
	SourceSSRC  uint32      `json:"source_ssrc"`
	Type        AnomalyType `json:"type"`
	Stage       Stage       `json:"stage"`
	OffsetStart int64       `json:"offset_start"`
	OffsetEnd   int64       `json:"offset_end"`
	SeqStart    uint16      `json:"seq_start"`
	SeqEnd      uint16      `json:"seq_end"`
	TimeStart   int64       `json:"time_start"`
	TimeEnd     int64       `json:"time_end"`
	Checksum    string      `json:"checksum"`
}

// Limits applied across the kernel; inputs exceeding them are rejected rather
// than processed unbounded.
const (
	MaxRecordBytes  = 1 << 20 // single framed record, 1 MiB
	MaxManifestRows = 100_000
	MaxInputBytes   = 1 << 34 // 16 GiB, keeps offsets well inside int64
)
