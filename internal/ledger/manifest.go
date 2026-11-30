// Package ledger stores the versioned, traceable anomaly manifest. Each
// manifest covers one input interval of one run and records every anomaly
// with its track, type, raw byte offset, sequence range, time range and a
// checksum. Serialization and ordering are fully deterministic, so running
// the same input twice produces byte-identical manifests and checksums.
package ledger

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"

	"mediad/internal/model"
)

// SchemaVersion is the current manifest schema. Older schemas are handled by
// the migrate package; this writer always emits the current version.
const SchemaVersion = 2

// Manifest is the on-disk, versioned anomaly list.
type Manifest struct {
	SchemaVersion int             `json:"schema_version"`
	CaseID        string          `json:"case_id"`
	TrackID       uint32          `json:"track_id"`
	InputStart    int64           `json:"input_start"`
	InputEnd      int64           `json:"input_end"`
	Anomalies     []model.Anomaly `json:"anomalies"`
	// ContentHash covers the ordered anomaly content, not the envelope.
	ContentHash string `json:"content_hash"`
}

// Ledger accumulates anomalies for one run and finalizes a manifest.
type Ledger struct {
	caseID  string
	trackID uint32
	entries []model.Anomaly
	nextSeq int
	seenIDs map[string]struct{}
}

// New opens an empty ledger for the given case/track.
func New(caseID string, trackID uint32) *Ledger {
	return &Ledger{
		caseID:  caseID,
		trackID: trackID,
		seenIDs: make(map[string]struct{}),
	}
}

// Add appends one anomaly after validating its interval. Offsets must be
// non-negative and ordered within [start,end]; the manifest length is capped
// by model.MaxManifestRows.
func (l *Ledger) Add(a model.Anomaly) error {
	if len(l.entries) >= model.MaxManifestRows {
		return model.NewError(model.StageLedger,
			fmt.Sprintf("manifest exceeds %d rows", model.MaxManifestRows), nil)
	}
	if a.OffsetStart < 0 || a.OffsetEnd < a.OffsetStart {
		return model.NewOffsetError(model.StageLedger, a.OffsetStart,
			"anomaly has invalid offset interval", nil)
	}
	if a.ID == "" {
		l.nextSeq++
		a.ID = fmt.Sprintf("AN-%06d", l.nextSeq)
	}
	if _, dup := l.seenIDs[a.ID]; dup {
		return model.NewError(model.StageLedger, "duplicate anomaly id "+a.ID, nil)
	}
	l.seenIDs[a.ID] = struct{}{}
	if a.TrackID == 0 {
		a.TrackID = l.trackID
	}
	l.entries = append(l.entries, a)
	return nil
}

// ordering gives a total, input-position-based order so output never depends
// on map iteration or arrival timing.
func ordering(a, b model.Anomaly) bool {
	if a.OffsetStart != b.OffsetStart {
		return a.OffsetStart < b.OffsetStart
	}
	if a.OffsetEnd != b.OffsetEnd {
		return a.OffsetEnd < b.OffsetEnd
	}
	if a.SeqStart != b.SeqStart {
		return a.SeqStart < b.SeqStart
	}
	if a.SeqEnd != b.SeqEnd {
		return a.SeqEnd < b.SeqEnd
	}
	if a.Type != b.Type {
		return a.Type < b.Type
	}
	return a.ID < b.ID
}

// ContentChecksum hashes the ordered anomaly rows (and case identity) in a
// canonical form. It is independent of JSON envelope formatting.
func ContentChecksum(caseID string, rows []model.Anomaly) string {
	h := sha256.New()
	fmt.Fprintf(h, "case=%s\n", caseID)
	for _, a := range rows {
		fmt.Fprintf(h, "%s|%d|%d|%s|%s|%d:%d|%d:%d|%d:%d|%s\n",
			a.ID, a.TrackID, a.SourceSSRC, a.Type, a.Stage,
			a.OffsetStart, a.OffsetEnd, a.SeqStart, a.SeqEnd,
			a.TimeStart, a.TimeEnd, a.Checksum)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Finalize sorts the entries, computes the content hash and returns the
// immutable manifest for the given input interval.
func (l *Ledger) Finalize(inputStart, inputEnd int64) (*Manifest, error) {
	if inputStart < 0 || inputEnd < inputStart {
		return nil, model.NewError(model.StageLedger, "invalid manifest input interval", nil)
	}
	rows := make([]model.Anomaly, len(l.entries))
	copy(rows, l.entries)
	sort.Slice(rows, func(i, j int) bool { return ordering(rows[i], rows[j]) })
	return &Manifest{
		SchemaVersion: SchemaVersion,
		CaseID:        l.caseID,
		TrackID:       l.trackID,
		InputStart:    inputStart,
		InputEnd:      inputEnd,
		Anomalies:     rows,
		ContentHash:   ContentChecksum(l.caseID, rows),
	}, nil
}

// Len reports the number of recorded anomalies.
func (l *Ledger) Len() int { return len(l.entries) }

// Marshal serializes a manifest deterministically (indented JSON with a
// trailing newline).
func Marshal(m *Manifest) ([]byte, error) {
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, model.NewError(model.StageLedger, "json marshal failed: "+err.Error(), err)
	}
	return append(out, '\n'), nil
}
