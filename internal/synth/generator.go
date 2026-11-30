// Package synth produces deterministic local RTP/RTCP record streams. No
// external media is used: every packet, offset and corruption is generated
// from fixed rules so repeated runs are byte-identical and the expected
// anomaly positions are known exactly.
package synth

import (
	"bytes"
	"fmt"

	stdrtcp "github.com/pion/rtcp"
	"github.com/pion/rtp"

	"mediad/internal/ingest"
	"mediad/internal/model"
)

// Case names accepted by the demo and verify commands.
const (
	CaseClean   = "clean"
	CaseCorrupt = "corrupt"
)

const (
	// TrackID is the single track used by the synthetic cases.
	TrackID uint32 = 1
	// ClockRate matches the unified rate so scale is identity.
	ClockRate uint32 = 90000
	// SrcA and SrcB are the two sources between which the corrupt case
	// switches.
	SrcA uint32 = 100
	SrcB uint32 = 200
	// UnknownSrc appears only in an un-mappable RTCP report.
	UnknownSrc uint32 = 999
)

// TruthAnomaly is one ground-truth expectation: its type and the exact raw
// frame offset where the pipeline must locate it.
type TruthAnomaly struct {
	Type     model.AnomalyType
	Offset   int64
	SeqStart uint16
	SeqEnd   uint16
}

// GroundTruth is the deterministic expectation set for a generated case.
type GroundTruth struct {
	Name              string
	Anomalies         []TruthAnomaly
	FirstAnomalyIndex int64 // -1 for the clean case
	LossSeqs          []uint16
	TruncatedSeqs     []uint16
	BadCRCSeqs        []uint16
	WrapSeqs          []uint16
	SwitchSeq         uint16 // 0xFFFF when no switch occurs
	BadRTCPSrc        uint32
	// FragmentSeqs bounds recovery fragments as [lo,hi] sequence ranges.
	FragmentSeqs [][2]uint16
}

// FirstAnomalyOffset returns the smallest ground-truth anomaly offset.
func (g *GroundTruth) FirstAnomalyOffset() int64 {
	if len(g.Anomalies) == 0 {
		return -1
	}
	min := g.Anomalies[0].Offset
	for _, a := range g.Anomalies[1:] {
		if a.Offset < min {
			min = a.Offset
		}
	}
	return min
}

// Generate builds the framed stream for a case and its ground truth.
func Generate(caseName string) ([]byte, *GroundTruth, error) {
	switch caseName {
	case CaseClean:
		return generateClean()
	case CaseCorrupt:
		return generateCorrupt()
	default:
		return nil, nil, fmt.Errorf("synth: unknown case %q", caseName)
	}
}

func rtpPacket(ssrc uint32, seq uint16, ts uint32, marker bool, payload []byte) ([]byte, error) {
	hdr := rtp.Header{
		Version:        2,
		PayloadType:    96,
		SSRC:           ssrc,
		SequenceNumber: seq,
		Timestamp:      ts,
	}
	if marker {
		hdr.Marker = true
	}
	p := &rtp.Packet{Header: hdr, Payload: payload}
	return p.Marshal()
}

func payloadFor(seq uint16) []byte {
	return []byte(fmt.Sprintf("payload-%04d", seq))
}

func senderReport(ssrc uint32, rtpTime uint32, packets uint32) ([]byte, error) {
	sr := &stdrtcp.SenderReport{
		SSRC: ssrc, RTPTime: rtpTime, PacketCount: packets,
		OctetCount: uint32(packets) * 12,
	}
	return sr.Marshal()
}

// frameBuilder wraps one persistent ingest.Writer so offsets accumulate
// across the whole stream.
type frameBuilder struct {
	buf *bytes.Buffer
	w   *ingest.Writer
}

func newFrameBuilder() *frameBuilder {
	var buf bytes.Buffer
	return &frameBuilder{buf: &buf, w: ingest.NewWriter(&buf)}
}

// rtp writes one RTP frame and returns its starting byte offset.
func (f *frameBuilder) rtp(raw []byte, declared uint32, crc *uint32) (int64, error) {
	return f.w.WriteFrame(false, raw, declared, crc)
}

// rtcp writes one RTCP frame and returns its starting byte offset.
func (f *frameBuilder) rtcp(raw []byte) (int64, error) {
	return f.w.WriteFrame(true, raw, 0, nil)
}

func (f *frameBuilder) bytes() []byte { return f.buf.Bytes() }
