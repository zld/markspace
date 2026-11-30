package synth

import (
	"mediad/internal/model"
)

// cleanPacketCount defines the in-order length of the clean case.
const cleanPacketCount = 24

func generateClean() ([]byte, *GroundTruth, error) {
	fb := newFrameBuilder()
	for seq := uint16(0); seq < cleanPacketCount; seq++ {
		raw, err := rtpPacket(SrcA, seq, uint32(seq)*90, seq == cleanPacketCount-1, payloadFor(seq))
		if err != nil {
			return nil, nil, err
		}
		if _, err := fb.rtp(raw, 0, nil); err != nil {
			return nil, nil, err
		}
	}
	sr, err := senderReport(SrcA, uint32(cleanPacketCount-1)*90, cleanPacketCount)
	if err != nil {
		return nil, nil, err
	}
	if _, err := fb.rtcp(sr); err != nil {
		return nil, nil, err
	}
	truth := &GroundTruth{
		Name: CaseClean, FirstAnomalyIndex: -1, BadRTCPSrc: 0,
		SwitchSeq:    0xFFFF,
		FragmentSeqs: [][2]uint16{{0, 11}, {12, 23}},
	}
	return fb.bytes(), truth, nil
}

// corruptPlan is the deterministic packet program for the corrupt case.
type corruptStep struct {
	seq      uint16
	src      uint32
	ts       uint32
	anomaly  string // "", "dup", "trunc", "badcrc", "wrap", "switch"
	declared uint32 // > payload length for truncation
	corrupt  bool   // force a wrong CRC
}

// wrap32 adds a delta to a 32-bit timestamp, wrapping modulo 2^32 exactly as
// a real RTP clock does. Both operands are runtime values so the addition
// wraps instead of tripping the compile-time constant overflow check.
func wrap32(base uint32, delta uint32) uint32 { return base + delta }

// Corrupt packet program (all RTP unless noted). The same fixed program is
// used every run so ground-truth offsets are exact.
func corruptSteps() []corruptStep {
	var nearWrap uint32 = 0xFFFFFFE0
	steps := []corruptStep{
		{seq: 0, src: SrcA, ts: nearWrap},
		{seq: 1, src: SrcA, ts: wrap32(nearWrap, 90)},
		// Reorder: 3 emitted before 2.
		{seq: 3, src: SrcA, ts: wrap32(nearWrap, 270)},
		{seq: 2, src: SrcA, ts: wrap32(nearWrap, 180)},
		{seq: 4, src: SrcA, ts: wrap32(nearWrap, 360)},
		// Duplicate of seq 4.
		{seq: 4, src: SrcA, ts: wrap32(nearWrap, 360), anomaly: "dup"},
		// seq 5 is omitted: a gap.
		{seq: 6, src: SrcA, ts: wrap32(nearWrap, 540)},
		{seq: 7, src: SrcA, ts: wrap32(nearWrap, 630)},
		// Timestamp wraparound inside source A: nearWrap+720 == 32.
		{seq: 8, src: SrcA, ts: wrap32(nearWrap, 720), anomaly: "wrap"},
		// Truncated packet: declared longer than buffered bytes.
		{seq: 9, src: SrcA, ts: wrap32(nearWrap, 810), anomaly: "trunc", declared: 64},
		// Bad CRC.
		{seq: 10, src: SrcA, ts: wrap32(nearWrap, 900), anomaly: "badcrc", corrupt: true},
		{seq: 11, src: SrcA, ts: wrap32(nearWrap, 990)},
		// Source switch with a small raw timestamp; new epoch, no rewind.
		{seq: 12, src: SrcB, ts: 5, anomaly: "switch"},
		{seq: 13, src: SrcB, ts: 95},
		{seq: 14, src: SrcB, ts: 185},
		{seq: 15, src: SrcB, ts: 275},
	}
	return steps
}

func generateCorrupt() ([]byte, *GroundTruth, error) {
	fb := newFrameBuilder()
	truth := &GroundTruth{
		Name: CaseCorrupt, BadRTCPSrc: UnknownSrc, SwitchSeq: 12,
		FragmentSeqs: [][2]uint16{{0, 5}, {6, 11}, {12, 15}},
	}
	// The single lost sequence (seq 5) shared by gap and loss bookkeeping.
	truth.LossSeqs = []uint16{5}

	for _, st := range corruptSteps() {
		payload := payloadFor(st.seq)
		declared := uint32(0)
		if st.anomaly == "trunc" {
			declared = st.declared
			payload = payload[:8] // buffered bytes are shorter than declared
		}
		raw, err := rtpPacket(st.src, st.seq, st.ts, false, payload)
		if err != nil {
			return nil, nil, err
		}
		var crc *uint32
		if st.corrupt {
			bad := uint32(0xDEADBEEF)
			crc = &bad
		}
		off, err := fb.rtp(raw, declared, crc)
		if err != nil {
			return nil, nil, err
		}
		switch st.anomaly {
		case "dup":
			truth.Anomalies = append(truth.Anomalies,
				truthAnom(model.AnomalyDuplicate, off, st.seq))
		case "trunc":
			truth.Anomalies = append(truth.Anomalies,
				truthAnom(model.AnomalyTruncated, off, st.seq))
			truth.TruncatedSeqs = append(truth.TruncatedSeqs, st.seq)
		case "badcrc":
			truth.Anomalies = append(truth.Anomalies,
				truthAnom(model.AnomalyChecksum, off, st.seq))
			truth.BadCRCSeqs = append(truth.BadCRCSeqs, st.seq)
		case "wrap":
			truth.Anomalies = append(truth.Anomalies,
				truthAnom(model.AnomalyWrap, off, st.seq))
			truth.WrapSeqs = append(truth.WrapSeqs, st.seq)
		case "switch":
			truth.Anomalies = append(truth.Anomalies,
				truthAnom(model.AnomalySourceSwitch, off, st.seq))
		}
	}

	// Valid SR for the current source; then an un-mappable SR.
	srOK, err := senderReport(SrcB, 275, 16)
	if err != nil {
		return nil, nil, err
	}
	if _, err := fb.rtcp(srOK); err != nil {
		return nil, nil, err
	}
	srBad, err := senderReport(UnknownSrc, 10, 1)
	if err != nil {
		return nil, nil, err
	}
	badOff, err := fb.rtcp(srBad)
	if err != nil {
		return nil, nil, err
	}
	truth.Anomalies = append(truth.Anomalies, TruthAnomaly{
		Type: model.AnomalyRTCPMapping, Offset: badOff,
	})

	truth.FirstAnomalyIndex = truth.FirstAnomalyOffset()
	return fb.bytes(), truth, nil
}

func truthAnom(kind model.AnomalyType, offset int64, seq uint16) TruthAnomaly {
	return TruthAnomaly{Type: kind, Offset: offset, SeqStart: seq, SeqEnd: seq}
}
