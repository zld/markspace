// Package pipeline wires the subsystems into one reusable processing kernel.
// It ingests framed records, reorders RTP within epochs, expands wraps and
// source switches onto the unified integer clock, projects RTCP reports and
// records every anomaly in a traceable ledger keyed by raw input offset.
package pipeline

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/pion/rtp"

	"mediad/internal/boundary"
	"mediad/internal/clock"
	"mediad/internal/ingest"
	"mediad/internal/ledger"
	"mediad/internal/model"
	"mediad/internal/reorder"
	rtcppkg "mediad/internal/rtcp"
	"mediad/internal/synth"
)

// TrackScale is the identity rational used by the synthetic cases, whose RTP
// clock rate equals the unified media rate.
func TrackScale() clock.Rational {
	return clock.Rational{Num: clock.MediaRate, Den: int64(synth.ClockRate)}
}

// Result is the traceable output of one kernel run over one input interval.
type Result struct {
	CaseID   string
	TrackID  uint32
	Manifest *ledger.Manifest
	// OrderedPackets are the reordered, CRC-valid RTP packets in expanded
	// sequence order. Gaps are absent by construction.
	OrderedPackets []OrderedPacket
	InputLength    int64
}

// OrderedPacket binds a validated packet to its resolved timeline position.
type OrderedPacket struct {
	Seq        uint16
	Expanded   int64
	SSRC       uint32
	Offset     int64
	UnifiedTS  clock.MediaTick
	EpochIndex int
	Payload    []byte
}

// Kernel holds the stateful processing machinery for one case.
type Kernel struct {
	caseID  string
	trackID uint32
	lg      *ledger.Ledger
	mapper  *boundary.Mapper
	window  *reorder.Window

	mappers map[uint32]*boundary.Mapper

	ordered []OrderedPacket
	// gapSeqs records expanded gap ranges so loss stays explicit.
	gapSeqs     [][2]int64
	established bool
}

// NewKernel builds a kernel for one case/track.
func NewKernel(caseID string, trackID uint32) (*Kernel, error) {
	m, err := boundary.NewMapper(trackID, TrackScale())
	if err != nil {
		return nil, err
	}
	return &Kernel{
		caseID: caseID, trackID: trackID,
		lg:     ledger.New(caseID, trackID),
		mapper: m, window: reorder.NewWindow(reorder.DefaultMaxReorder),
		mappers: map[uint32]*boundary.Mapper{},
	}, nil
}

// Process runs the framed stream to completion and finalizes the manifest.
func (k *Kernel) Process(stream []byte) (*Result, error) {
	recs, err := ingest.ReadAll(bytes.NewReader(stream))
	if err != nil {
		return nil, err
	}
	var inputLen int64
	for _, rec := range recs {
		if rec.IsRTCP {
			if err := k.handleRTCP(rec); err != nil {
				return nil, err
			}
			continue
		}
		if err := k.handleRTP(rec); err != nil {
			return nil, err
		}
	}
	// Close the reorder window; terminal gaps become anomalies.
	for _, ev := range k.window.Flush() {
		if err := k.handleWindowEvent(ev); err != nil {
			return nil, err
		}
	}
	// Input length is one past the final frame, computed from exact lengths.
	if len(recs) > 0 {
		last := recs[len(recs)-1]
		inputLen = last.Offset + last.FrameLen
	}
	mf, err := k.lg.Finalize(0, inputLen)
	if err != nil {
		return nil, err
	}
	return &Result{
		CaseID: k.caseID, TrackID: k.trackID, Manifest: mf,
		OrderedPackets: k.ordered, InputLength: inputLen,
	}, nil
}

// handleRTP validates, reorders and maps one RTP record.
func (k *Kernel) handleRTP(rec *ingest.Record) error {
	// A failed frame CRC is an anomaly; the packet is not trusted and is
	// dropped rather than parsed.
	if !rec.CRCValid {
		return k.record(model.Anomaly{
			TrackID: k.trackID, Type: model.AnomalyChecksum, Stage: model.StageIngest,
			OffsetStart: rec.Offset, OffsetEnd: rec.Offset + 1,
			Checksum: shortHash(rec.Payload),
		})
	}
	if rec.Truncated {
		if err := k.record(model.Anomaly{
			TrackID: k.trackID, Type: model.AnomalyTruncated, Stage: model.StageIngest,
			OffsetStart: rec.Offset, OffsetEnd: rec.Offset + 1,
			Checksum: shortHash(rec.Payload),
		}); err != nil {
			return err
		}
		// Truncated but CRC-valid frames still carry parseable headers; the
		// incomplete payload is passed through without fabricating bytes.
	}

	var pkt rtp.Packet
	if err := pkt.Unmarshal(rec.Payload); err != nil {
		return model.NewOffsetError(model.StageIngest, rec.Offset,
			"rtp unmarshal failed: "+err.Error(), err)
	}

	if !k.established {
		if _, err := k.mapper.Begin(pkt.SSRC, pkt.Timestamp, rec.Offset); err != nil {
			return err
		}
		k.mappers[pkt.SSRC] = k.mapper
		k.established = true
	} else if pkt.SSRC != k.mapper.Current().SourceSSRC {
		if err := k.switchSource(pkt.SSRC, pkt.Timestamp, rec.Offset); err != nil {
			return err
		}
	}

	wp := &reorder.Packet{
		RTP: &pkt, Raw: rec.Payload, Offset: rec.Offset, SSRC: pkt.SSRC,
	}
	events, dup, err := k.window.Insert(wp)
	if err != nil {
		return err
	}
	if dup {
		return k.record(model.Anomaly{
			TrackID: k.trackID, SourceSSRC: pkt.SSRC,
			Type: model.AnomalyDuplicate, Stage: model.StageReorder,
			OffsetStart: rec.Offset, OffsetEnd: rec.Offset + 1,
			SeqStart: pkt.SequenceNumber, SeqEnd: pkt.SequenceNumber,
			Checksum: shortHash(rec.Payload),
		})
	}
	for _, ev := range events {
		if err := k.handleWindowEvent(ev); err != nil {
			return err
		}
	}
	return nil
}

// switchSource opens a new epoch and records the boundary anomaly with the
// old->new mapping evidence.
func (k *Kernel) switchSource(ssrc uint32, rawTS uint32, offset int64) error {
	// Drain the outgoing source's window while its mapper is still current,
	// so its buffered packets, wraps and terminal gaps resolve correctly.
	for _, old := range k.window.Flush() {
		if err := k.handleWindowEvent(old); err != nil {
			return err
		}
	}

	ev, err := k.mapper.SwitchSource(ssrc, rawTS, offset)
	if err != nil {
		return err
	}
	k.mappers[ssrc] = k.mapper
	// A new epoch gets a fresh reorder window; sequence restarts there.
	k.window = reorder.NewWindow(reorder.DefaultMaxReorder)
	return k.record(model.Anomaly{
		TrackID: k.trackID, SourceSSRC: ssrc,
		Type: model.AnomalySourceSwitch, Stage: model.StageBoundary,
		OffsetStart: offset, OffsetEnd: offset + 1,
		TimeStart: int64(ev.PrevUnifiedTS), TimeEnd: int64(rawTS),
		Checksum: shortHash([]byte(fmt.Sprintf("switch:%d:%d", ev.FromSSRC, ev.ToSSRC))),
	})
}

// handleWindowEvent turns ordered window output into mapped packets or gap
// anomalies.
func (k *Kernel) handleWindowEvent(ev reorder.Event) error {
	switch ev.Kind {
	case reorder.EventPacket:
		p := ev.Packet
		res, err := k.mapper.Resolve(p.SSRC, p.RTP.Timestamp, p.Offset)
		if err != nil {
			return err
		}
		if res.WrapHappened {
			if err := k.record(model.Anomaly{
				TrackID: k.trackID, SourceSSRC: p.SSRC,
				Type: model.AnomalyWrap, Stage: model.StageBoundary,
				OffsetStart: p.Offset, OffsetEnd: p.Offset + 1,
				SeqStart: p.RTP.SequenceNumber, SeqEnd: p.RTP.SequenceNumber,
				TimeStart: int64(res.ExpandedTS), TimeEnd: int64(res.UnifiedTS),
				Checksum: shortHash(p.Raw),
			}); err != nil {
				return err
			}
		}
		k.ordered = append(k.ordered, OrderedPacket{
			Seq: p.RTP.SequenceNumber, Expanded: p.ExpandedSeq, SSRC: p.SSRC,
			Offset: p.Offset, UnifiedTS: res.UnifiedTS,
			EpochIndex: res.Epoch.Index, Payload: p.RTP.Payload,
		})
	case reorder.EventGap:
		k.gapSeqs = append(k.gapSeqs, [2]int64{ev.GapStart, ev.GapEnd})
		if err := k.record(model.Anomaly{
			TrackID: k.trackID, SourceSSRC: k.mapper.Current().SourceSSRC,
			Type: model.AnomalyGap, Stage: model.StageReorder,
			OffsetStart: ev.Offset, OffsetEnd: ev.Offset + 1,
			SeqStart: uint16(ev.GapStart), SeqEnd: uint16(ev.GapEnd),
			TimeStart: ev.GapStart, TimeEnd: ev.GapEnd,
			Checksum: shortHash([]byte(fmt.Sprintf("gap:%d:%d", ev.GapStart, ev.GapEnd))),
		}); err != nil {
			return err
		}
		// Loss is recorded explicitly and never turned into recovered data.
		return k.record(model.Anomaly{
			TrackID: k.trackID, SourceSSRC: k.mapper.Current().SourceSSRC,
			Type: model.AnomalyLoss, Stage: model.StageRecover,
			OffsetStart: ev.Offset, OffsetEnd: ev.Offset + 1,
			SeqStart: uint16(ev.GapStart), SeqEnd: uint16(ev.GapEnd),
			TimeStart: ev.GapStart, TimeEnd: ev.GapEnd,
			Checksum: shortHash([]byte(fmt.Sprintf("loss:%d:%d", ev.GapStart, ev.GapEnd))),
		})
	}
	return nil
}

// handleRTCP projects a compound RTCP record through the epoch mappers.
func (k *Kernel) handleRTCP(rec *ingest.Record) error {
	batch, anomalies, err := rtcppkg.Project(rec.Payload, rec.Offset, k.mappers)
	if err != nil {
		return err
	}
	for i := range anomalies {
		a := anomalies[i]
		a.TrackID = k.trackID
		if err := k.record(a); err != nil {
			return err
		}
	}
	_ = batch
	return nil
}

func (k *Kernel) record(a model.Anomaly) error { return k.lg.Add(a) }

// shortHash is a compact deterministic fingerprint for anomaly evidence.
func shortHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}
