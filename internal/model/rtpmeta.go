package model

import (
	"encoding/json"

	"github.com/pion/rtp"
)

// RTPRecord is the downstream-facing header record derived from one canonical
// sample. Only the RTP header is recorded — no media payload is packetized —
// so a downstream consumer can cross-check timestamp mapping without a
// decoder. All records for one track share SSRC and clock rate.
type RTPRecord struct {
	SourceTrackID uint32 `json:"source_track_id"`
	TargetTrackID uint32 `json:"target_track_id"`
	Sequence      uint16 `json:"sequence"`
	Timestamp     uint32 `json:"timestamp"`
	SSRC          uint32 `json:"ssrc"`
	PayloadType   uint8  `json:"payload_type"`
	Marker        bool   `json:"marker"`
	SampleIndex   int    `json:"sample_index"`
	SampleSHA256  string `json:"sample_sha256"`
}

// RTPConfig parameterizes record generation.
type RTPConfig struct {
	SSRC        uint32
	PayloadType uint8
	// ClockRate is the RTP clock rate in Hz; it equals the target timescale.
	ClockRate uint32
}

// BuildRTPRecords converts every remuxed sample row into an RTP header record.
// The RTP timestamp is the target DTS cast to uint32 (RTP timestamps are
// 32-bit and wrap naturally); sequence numbers are contiguous per track and
// the marker bit is set on sync samples.
func BuildRTPRecords(mapped []MappedTrack, res *RemuxResult, cfg RTPConfig) ([]RTPRecord, error) {
	if cfg.ClockRate == 0 {
		return nil, NewFault(CodeTimescaleOverflow, StageRemux, 0,
			"RTP clock rate must be non-zero")
	}
	seqByTrack := map[uint32]uint16{}
	records := make([]RTPRecord, 0, len(res.Samples))
	for _, row := range res.Samples {
		seq := seqByTrack[row.SourceTrackID]
		hdr := rtp.Header{
			Version:        2,
			PayloadType:    cfg.PayloadType,
			SequenceNumber: seq,
			Timestamp:      uint32(row.TargetDTS),
			SSRC:           cfg.SSRC,
		}
		// marker on sync samples: locate the source sample's sync flag.
		var marker bool
		for _, mt := range mapped {
			if mt.Track.TrackID == row.SourceTrackID {
				if row.Index < len(mt.Track.Samples) {
					marker = mt.Track.Samples[row.Index].IsSync
				}
				break
			}
		}
		hdr.Marker = marker
		// Marshal/Unmarshal round-trip proves the header is wire-valid and
		// exercises the pion/rtp dependency used by downstream verification.
		raw, err := hdr.Marshal()
		if err != nil {
			return nil, NewFault(CodeBadBox, StageRemux, 0, "marshal RTP header: %v", err)
		}
		var check rtp.Header
		if _, err := check.Unmarshal(raw); err != nil {
			return nil, NewFault(CodeBadBox, StageRemux, 0, "unmarshal RTP header: %v", err)
		}
		if check.Timestamp != hdr.Timestamp || check.SequenceNumber != seq {
			return nil, NewFault(CodeManifestMismatch, StageRemux, 0,
				"RTP header round-trip mismatch on sample %d", row.Index)
		}
		records = append(records, RTPRecord{
			SourceTrackID: row.SourceTrackID,
			TargetTrackID: row.TargetTrackID,
			Sequence:      seq,
			Timestamp:     hdr.Timestamp,
			SSRC:          cfg.SSRC,
			PayloadType:   cfg.PayloadType,
			Marker:        marker,
			SampleIndex:   row.Index,
			SampleSHA256:  row.SampleSHA256,
		})
		seqByTrack[row.SourceTrackID] = seq + 1
	}
	return records, nil
}

// RTPRecordsJSON renders records deterministically for manifests/cli output.
func RTPRecordsJSON(records []RTPRecord) ([]byte, error) {
	return json.MarshalIndent(records, "", "  ")
}
