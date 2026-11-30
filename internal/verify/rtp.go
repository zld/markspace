package verify

import (
	"encoding/base64"
	"fmt"

	"github.com/pion/rtp"

	"medialab/internal/clock"
)

// RTPObservation is the result of parsing one manifest RTP packet.
type RTPObservation struct {
	// CaptureTimestamp is the absolute capture timestamp extension value, if
	// the packet carries one.
	CaptureTimestamp uint64
	HasCaptureTime   bool
	RTPTimestamp     uint32
	SSRC             uint32
}

// ParseRTPPacket decodes a base64 RTP packet from a manifest and extracts
// its header extension data. The packet is parsed with pion/rtp, so the
// manifest's wire form is validated rather than trusted at face value.
func ParseRTPPacket(encoded string, extensionID uint8) (RTPObservation, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return RTPObservation{}, clock.Wrap(0, 0, clock.StageVerify, "rtp",
			fmt.Errorf("decode base64 packet: %w", err))
	}
	var pkt rtp.Packet
	if err := pkt.Unmarshal(raw); err != nil {
		return RTPObservation{}, clock.Wrap(0, 0, clock.StageVerify, "rtp",
			fmt.Errorf("parse RTP packet: %w", err))
	}
	if pkt.Version != 2 {
		return RTPObservation{}, clock.Wrap(0, 0, clock.StageVerify, "rtp",
			fmt.Errorf("unexpected RTP version %d", pkt.Version))
	}
	obs := RTPObservation{RTPTimestamp: pkt.Timestamp, SSRC: pkt.SSRC}
	payload := pkt.GetExtension(extensionID)
	if payload == nil {
		return obs, nil
	}
	var capture rtp.AbsCaptureTimeExtension
	if err := capture.Unmarshal(payload); err != nil {
		// The extension may be present but use another format; its absence
		// as an absolute capture time is not an error by itself.
		return obs, nil
	}
	obs.CaptureTimestamp = capture.Timestamp
	obs.HasCaptureTime = true
	return obs, nil
}
