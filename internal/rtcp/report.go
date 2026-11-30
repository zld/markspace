// Package rtcp parses RTCP compound records and projects sender/receiver
// reports onto the same unified integer media scale as RTP tracks. Every
// mapping failure is returned as a structured error (or anomaly) carrying the
// raw packet offset and the rtcp stage; a report that cannot be placed is
// never silently dropped.
package rtcp

import (
	stdrtcp "github.com/pion/rtcp"

	"mediad/internal/boundary"
	"mediad/internal/clock"
	"mediad/internal/model"
)

// SenderView is a sender report projected onto the unified timeline.
type SenderView struct {
	SSRC        uint32
	UnifiedTS   clock.MediaTick
	PacketCount uint32
	OctetCount  uint32
	Offset      int64
}

// ReceptionView is one report block projected onto the unified timeline.
type ReceptionView struct {
	ReporterSSRC uint32 // SSRC that emitted the enclosing SR/RR
	SourceSSRC   uint32 // SSRC the block describes
	FractionLost uint8
	PacketsLost  uint32
	Jitter       uint32
	Offset       int64
}

// Batch is the decoded content of one compound RTCP record.
type Batch struct {
	Offset     int64
	Senders    []SenderView
	Receptions []ReceptionView
}

// Parse decodes a compound RTCP payload without projecting it.
func Parse(payload []byte, offset int64) ([]stdrtcp.Packet, error) {
	pkts, err := stdrtcp.Unmarshal(payload)
	if err != nil {
		return nil, model.NewOffsetError(model.StageRTCP, offset,
			"rtcp unmarshal failed: "+err.Error(), err)
	}
	return pkts, nil
}

// Project decodes and maps a compound RTCP record onto the unified timeline
// through the per-track boundary mappers. Reports whose SSRC has no epoch
// mapping produce an AnomalyRTCPMappingFailed entry instead of aborting the
// whole batch; genuinely malformed records return a structured error.
func Project(payload []byte, offset int64, mappers map[uint32]*boundary.Mapper) (*Batch, []model.Anomaly, error) {
	pkts, err := Parse(payload, offset)
	if err != nil {
		return nil, nil, err
	}
	batch := &Batch{Offset: offset}
	var anomalies []model.Anomaly

	for _, p := range pkts {
		switch v := p.(type) {
		case *stdrtcp.SenderReport:
			u, mapErr := mapRTPTime(v.SSRC, v.RTPTime, offset, mappers)
			if mapErr != nil {
				anomalies = append(anomalies, mappingAnomaly(v.SSRC, offset, mapErr))
				break
			}
			batch.Senders = append(batch.Senders, SenderView{
				SSRC: v.SSRC, UnifiedTS: u,
				PacketCount: v.PacketCount, OctetCount: v.OctetCount, Offset: offset,
			})
			for _, rb := range v.Reports {
				batch.Receptions = append(batch.Receptions, blockView(v.SSRC, rb, offset))
			}
		case *stdrtcp.ReceiverReport:
			for _, rb := range v.Reports {
				batch.Receptions = append(batch.Receptions, blockView(v.SSRC, rb, offset))
			}
		default:
			// Other RTCP packet types (SDES, BYE, ...) carry no clock to map.
			continue
		}
	}
	return batch, anomalies, nil
}

func mapRTPTime(ssrc uint32, rtpTS uint32, offset int64, mappers map[uint32]*boundary.Mapper) (clock.MediaTick, error) {
	m, ok := mappers[ssrc]
	if !ok {
		return 0, model.NewOffsetError(model.StageRTCP, offset,
			"no track mapper for RTCP SSRC", boundary.ErrUnknownSSRC)
	}
	return m.MapRTCP(ssrc, rtpTS, offset)
}

func blockView(reporter uint32, rb stdrtcp.ReceptionReport, offset int64) ReceptionView {
	return ReceptionView{
		ReporterSSRC: reporter,
		SourceSSRC:   rb.SSRC,
		FractionLost: rb.FractionLost,
		PacketsLost:  rb.TotalLost,
		Jitter:       rb.Jitter,
		Offset:       offset,
	}
}

func mappingAnomaly(ssrc uint32, offset int64, err error) model.Anomaly {
	return model.Anomaly{
		TrackID:     0,
		SourceSSRC:  ssrc,
		Type:        model.AnomalyRTCPMapping,
		Stage:       model.StageRTCP,
		OffsetStart: offset,
		OffsetEnd:   offset,
		Checksum:    digestOf(err.Error()),
	}
}
