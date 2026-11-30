package fixture

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"

	"github.com/pion/rtp"

	"tsregress/internal/fault"
)

// Corpus constants shared by the generator, the demo and the tests.
const (
	// renderSegments is the number of published fragments per rendition.
	renderSegments = 4
	// rtpMTU is the payload bytes carried per RTP packet. Two TS packets
	// plus headers keeps the arithmetic easy to reason about.
	rtpMTU = 376
	// baseSeq is the first RTP sequence number.
	baseSeq = 1000
)

// rtpPayloadType is the dynamic payload type used for the MPEG-TS mapping.
const rtpPayloadType = 33

// RTPPacket is one capture record, before any injection.
type RTPPacket struct {
	Ordinal       uint64 `json:"ordinal"`
	Offset        int64  `json:"offset"`
	Seq           uint16 `json:"seq"`
	SSRC          uint32 `json:"ssrc"`
	Marker        bool   `json:"marker"`
	BitrateBPS    int64  `json:"bitrate_bps"`
	PayloadSHA256 string `json:"payload_sha256"`
	Payload       []byte `json:"payload"`
}

// Capture is the RTP-wrapped rendition stream as fed to the RTP subsystem.
type Capture struct {
	Rendition string      `json:"rendition"`
	Packets   []RTPPacket `json:"packets"`
	// Injected lists the classes applied to this capture.
	Injected []string `json:"injected"`
}

// CapturePath returns the capture file for a rendition under Dir.
func CapturePath(dir, rendition string) string {
	return filepath.Join(dir, "rtp", rendition+".json")
}

// BuildCapture wraps a transport stream into RTP packets and applies the
// requested input-order damage. The returned capture is the arrival order;
// sequence numbers preserve the sender order so the reorderer can undo the
// damage.
func BuildCapture(tsBytes []byte, rendition string, in Injections, seed int64) *Capture {
	rng := rand.New(rand.NewSource(seed))
	cap := &Capture{Rendition: rendition, Injected: in.Labels()}
	ssrc := uint32(0x5EED0000) | uint32(len(rendition))

	var packets []RTPPacket
	seq := uint16(baseSeq)
	for off := 0; off < len(tsBytes); off += rtpMTU {
		end := off + rtpMTU
		if end > len(tsBytes) {
			end = len(tsBytes)
		}
		payload := append([]byte(nil), tsBytes[off:end]...)
		// Each RTP packet begins on a TS boundary; mark the first packet of
		// a payload that starts with a sync byte.
		marker := false
		pkt := rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				PayloadType:    rtpPayloadType,
				SequenceNumber: seq,
				Timestamp:      uint32(off / rtpMTU * 3600),
				SSRC:           ssrc,
				Marker:         marker,
			},
			Payload: payload,
		}
		raw, err := pkt.Marshal()
		if err != nil {
			panic(err) // fixed header fields cannot fail
		}
		_ = raw
		packets = append(packets, RTPPacket{
			Seq: seq, SSRC: ssrc, BitrateBPS: 0,
		})
		packets[len(packets)-1].Payload = payload
		seq++
	}

	packets = applyInputDamage(packets, in, rng, seed)

	// Assign arrival ordinals, offsets and payload hashes in final order.
	offset := int64(0)
	for i := range packets {
		packets[i].Ordinal = uint64(i)
		packets[i].Offset = offset
		offset += int64(len(packets[i].Payload)) + 12
		sum := sha256.Sum256(packets[i].Payload)
		packets[i].PayloadSHA256 = hex.EncodeToString(sum[:])
	}
	cap.Packets = packets
	return cap
}

// applyInputDamage permutes, duplicates and drops packets in arrival order.
// A dropped packet is removed entirely; the receiver can only observe the
// resulting sequence gap.
func applyInputDamage(in []RTPPacket, inj Injections, base *rand.Rand, seed int64) []RTPPacket {
	out := append([]RTPPacket(nil), in...)

	if inj.Bandwidth {
		// Bandwidth drifts down and back up across the capture. It only
		// changes the reorderer's wait window.
		n := len(out)
		for i := range out {
			// 6 Mbps tapering to 400 kbps and back to 4 Mbps.
			phase := float64(i) / float64(n)
			bps := 4_000_000 + int64(2_000_000*mathCos(phase*6.283185))
			if phase > 0.4 && phase < 0.7 {
				bps = 400_000
			}
			out[i].BitrateBPS = bps
		}
	}

	if inj.Reorder {
		// Swap runs of adjacent packets at a deterministic set of places.
		rng := rand.New(rand.NewSource(seed + 1))
		for i := 0; i+1 < len(out); i++ {
			if rng.Intn(11) == 0 {
				out[i], out[i+1] = out[i+1], out[i]
			}
		}
		// One larger inversion: move a packet several places later.
		if len(out) > 40 {
			p := out[20]
			copy(out[20:25], out[21:26])
			out[25] = p
		}
	}

	if inj.Duplicates {
		rng := rand.New(rand.NewSource(seed + 2))
		var dup []RTPPacket
		for i, p := range out {
			dup = append(dup, p)
			if i%53 == 17 {
				dup = append(dup, p)
			}
			if i == 100 && len(out) > 100 {
				dup = append(dup, out[99]) // adjacent retransmission
			}
		}
		_ = rng
		out = dup
	}

	if inj.BurstLoss {
		// Two bursts of consecutive packet loss, plus one isolated loss.
		var kept []RTPPacket
		for i, p := range out {
			if (i >= 140 && i < 144) || (i >= 260 && i < 266) || i == 330 {
				continue
			}
			kept = append(kept, p)
		}
		out = kept
	}
	return out
}

// mathCos is a small cosine good enough for a bandwidth envelope; it avoids
// pulling math into the hot path for a purely cosmetic signal.
func mathCos(x float64) float64 {
	// Range reduce into [0, 2pi).
	const twoPi = 6.283185307179586
	for x > twoPi {
		x -= twoPi
	}
	for x < -twoPi {
		x += twoPi
	}
	term := 1.0
	sum := 1.0
	xx := x * x
	for n := 1; n < 12; n++ {
		term *= -xx / float64((2*n-1)*(2*n))
		sum += term
	}
	return sum
}

// SaveCapture writes a capture deterministically compressed as JSON.
func SaveCapture(path string, c *Capture) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// LoadCapture reads a capture written by SaveCapture.
func LoadCapture(path string) (*Capture, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Capture
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("capture %s: %w", path, err)
	}
	return &c, nil
}

// MarshalRTP rebuilds the wire bytes for one capture record so the RTP
// parser path is exercised rather than bypassed.
func MarshalRTP(p RTPPacket) ([]byte, error) {
	pkt := rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			PayloadType:    rtpPayloadType,
			SequenceNumber: p.Seq,
			Timestamp:      uint32(p.Ordinal * 3600),
			SSRC:           p.SSRC,
			Marker:         p.Marker,
		},
		Payload: p.Payload,
	}
	return pkt.Marshal()
}

// ExpectedFaults describes which anomaly classes the generator guarantees
// for an injection set. The demo uses it to assert detection coverage.
func ExpectedFaults(in Injections) []fault.Code {
	var out []fault.Code
	if in.Reorder {
		out = append(out, fault.CodeRTPReordered)
	}
	if in.Duplicates {
		out = append(out, fault.CodeRTPDuplicate)
	}
	if in.BurstLoss {
		out = append(out, fault.CodeRTPGap, fault.CodeCCGap)
	}
	if in.PCRWrap {
		out = append(out, fault.CodePCRWrap)
	}
	if in.PSICRCOr {
		out = append(out, fault.CodePSICRC)
	}
	if in.PSIVersion {
		out = append(out, fault.CodePSIVersion)
	}
	if in.Truncated {
		out = append(out, fault.CodeTSTruncated)
	}
	if in.CorruptCheck {
		out = append(out, fault.CodeCheckpointCorrupt)
	}
	return out
}

func init() {
	_ = binary.BigEndian
}
