// Package fixture generates self-contained regression fixtures: a valid MP4
// with image samples, a frame manifest and an RTP trace, plus corrupted and
// boundary variants with known injection offsets.
package fixture

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pion/rtp"

	"rtpregress/internal/clock"
	"rtpregress/internal/frames"
	"rtpregress/internal/rtptrace"
)

// Parameters shared by all fixtures.
const (
	FrameCount  = 8
	Timescale   = 90000
	TicksPerFrm = 3000
	TrackID     = 1
	SSRC        = 0x11223344
	BaseSeq     = 100
)

// framePayload derives deterministic frame bytes from the frame index.
func framePayload(i int) []byte {
	seed := sha256.Sum256([]byte(fmt.Sprintf("frame-%d", i)))
	n := 400 + i*7
	out := make([]byte, n)
	for j := range out {
		out[j] = seed[j%len(seed)] ^ byte(j)
	}
	return out
}

// fragSizes splits a frame into two RTP fragments.
func fragSizes(n int) []uint32 {
	half := uint32(n / 2)
	return []uint32{half, uint32(n) - half}
}

// Expect records the known injection offset of a corrupted fixture.
type Expect struct {
	ErrorOffset int64 `json:"error_offset"`
}

// writeSet writes one fixture directory from prepared parts.
func writeSet(dir string, video []byte, m *frames.Manifest, trace []byte, expect *Expect) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "video.mp4"), video, 0o644); err != nil {
		return err
	}
	mdata, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "frames.json"), mdata, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "rtp.bin"), trace, 0o644); err != nil {
		return err
	}
	if expect != nil {
		edata, err := json.Marshal(expect)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "expect.json"), edata, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// buildManifest describes the frames at their MP4 offsets.
func buildManifest(payloads [][]byte, offsets []int64) *frames.Manifest {
	m := &frames.Manifest{
		Source:   "video.mp4",
		TrackID:  TrackID,
		Timebase: clock.Timebase{Num: 1, Den: Timescale},
	}
	for i, p := range payloads {
		sum := sha256.Sum256(p)
		m.Frames = append(m.Frames, frames.FrameMeta{
			Index:     uint32(i),
			Ticks:     uint64(i) * TicksPerFrm,
			Offset:    offsets[i],
			Length:    uint32(len(p)),
			SHA256:    fmt.Sprintf("%x", sum),
			FragSizes: fragSizes(len(p)),
		})
	}
	return m
}

// packet builds one RTP packet carrying a frame fragment.
func packet(seq uint16, frameIdx uint32, fragIdx, fragCount uint16, frag []byte, ts uint32) []byte {
	payload := rtptrace.EncodePayload(rtptrace.PayloadHeader{
		FrameIndex: frameIdx, FragIndex: fragIdx, FragCount: fragCount,
	}, frag)
	raw, err := marshalRTP(seq, ts, payload)
	if err != nil {
		panic(err)
	}
	rec := make([]byte, 2+len(raw))
	binary.BigEndian.PutUint16(rec, uint16(len(raw)))
	copy(rec[2:], raw)
	return rec
}

// marshalRTP serializes one RTP packet.
func marshalRTP(seq uint16, ts uint32, payload []byte) ([]byte, error) {
	pkt := &rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			SequenceNumber: seq,
			Timestamp:      ts,
			SSRC:           SSRC,
			PayloadType:    96,
		},
		Payload: payload,
	}
	return pkt.Marshal()
}
