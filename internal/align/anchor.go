package align

import (
	"avcheck/internal/clock"
	"avcheck/internal/fault"
	"github.com/pion/rtp"
)

// Anchor is one RTP timestamp observation used to validate, never replace,
// the fMP4 mapping.
type Anchor struct {
	Payload      []byte `json:"-"`
	RTPTimestamp uint32 `json:"rtp_timestamp"`
	// MediaNS is the fMP4 decode time that the anchor claims to mark.
	MediaNS int64 `json:"media_ns"`
	// ClockRate is the RTP clock, in Hz.
	ClockRate uint32 `json:"clock_rate"`
}

// AnchorCheck is the outcome of validating one anchor.
type AnchorCheck struct {
	RTPTimestamp    uint32 `json:"rtp_timestamp"`
	MediaNS         int64  `json:"media_ns"`
	MappedNS        int64  `json:"mapped_ns"`
	DeltaNS         int64  `json:"delta_ns"`
	WithinTolerance bool   `json:"within_tolerance"`
	Reason          string `json:"reason,omitempty"`
}

// AnchorReport summarizes all anchor checks.
type AnchorReport struct {
	Checks     []AnchorCheck `json:"checks"`
	MaxDeltaNS int64         `json:"max_delta_ns"`
	AllValid   bool          `json:"all_valid"`
}

// ParseRTP decodes one RTP packet from raw bytes.
func ParseRTP(data []byte) (*rtp.Packet, error) {
	pkt := &rtp.Packet{}
	if err := pkt.Unmarshal(data); err != nil {
		return nil, fault.Wrap(fault.StageVerify, fault.ReasonAnchorMismatch, 0, err)
	}
	return pkt, nil
}

// EncodeRTP serializes an RTP packet for fixtures.
func EncodeRTP(pkt *rtp.Packet) ([]byte, error) {
	b, err := pkt.Marshal()
	if err != nil {
		return nil, fault.Wrap(fault.StageVerify, fault.ReasonAnchorMismatch, 0, err)
	}
	return b, nil
}

// CheckAnchors validates RTP timestamp anchors against the fMP4 timeline.
// The first anchor establishes the offset between RTP ticks and media
// nanoseconds; each later anchor must land within toleranceNS of the fMP4
// time once that offset is applied. A mismatch is evidence of a broken
// mapping and is reported; the fMP4 times are never modified.
func CheckAnchors(anchors []Anchor, toleranceNS int64) (AnchorReport, error) {
	report := AnchorReport{AllValid: true}
	if len(anchors) == 0 {
		report.AllValid = false
		return report, fault.New(fault.StageVerify, fault.ReasonAnchorMismatch, -1,
			"no RTP anchors were supplied")
	}
	base := anchors[0]
	if base.ClockRate == 0 {
		return report, fault.New(fault.StageVerify, fault.ReasonAnchorMismatch, -1,
			"anchor has zero RTP clock rate")
	}
	for _, a := range anchors {
		if a.ClockRate != base.ClockRate {
			return report, fault.New(fault.StageVerify, fault.ReasonAnchorMismatch, -1,
				"anchors disagree on RTP clock rate: %d vs %d", a.ClockRate, base.ClockRate)
		}
	}
	tl := clock.Timeline{Timescale: base.ClockRate}
	// Difference in RTP ticks, wrapped once to tolerate 32-bit rollover.
	for _, a := range anchors {
		deltaTicks := int64(uint32(a.RTPTimestamp - base.RTPTimestamp))
		deltaNS, err := tl.ToNanos(deltaTicks, -1)
		if err != nil {
			return report, err
		}
		mapped := base.MediaNS + deltaNS
		delta := mapped - a.MediaNS
		if delta < 0 {
			delta = -delta
		}
		check := AnchorCheck{
			RTPTimestamp:    a.RTPTimestamp,
			MediaNS:         a.MediaNS,
			MappedNS:        mapped,
			DeltaNS:         delta,
			WithinTolerance: delta <= toleranceNS,
		}
		if !check.WithinTolerance {
			check.Reason = "RTP anchor disagrees with the fMP4 time beyond tolerance"
			report.AllValid = false
		}
		if delta > report.MaxDeltaNS {
			report.MaxDeltaNS = delta
		}
		report.Checks = append(report.Checks, check)
	}
	return report, nil
}

// BuildRTPPacket constructs a small RTP packet carrying a text payload.
// It exists so fixtures can embed anchors without external media.
func BuildRTPPacket(seq uint16, timestamp uint32, payload string) *rtp.Packet {
	return &rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			PayloadType:    96,
			SequenceNumber: seq,
			Timestamp:      timestamp,
			SSRC:           0x4156434b,
		},
		Payload: []byte(payload),
	}
}

// AnchorFromRTP converts an RTP packet into an anchor for validation.
func AnchorFromRTP(pkt *rtp.Packet, mediaNS int64, clockRate uint32) Anchor {
	return Anchor{RTPTimestamp: pkt.Timestamp, MediaNS: mediaNS, ClockRate: clockRate}
}
