package fixture

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"tsregress/internal/psi"
)

// generateSynthetic builds a structurally valid corpus with no external
// encoder: one video and one audio PID, PAT/PMT, PCR, and deterministic
// payload bytes. It exists so the pipeline can be exercised on hosts without
// FFmpeg; evidence extraction is reported as unavailable rather than faked.
func generateSynthetic(opts Options, mediaDir string) (*Manifest, error) {
	segDur := opts.DurationMS / renderSegments
	m := &Manifest{
		Version: 1, Source: "synthetic", DurationMS: int64(opts.DurationMS),
		FrameRateNum: frameRate, FrameRateDen: 1, AudioRate: audioRate,
	}
	// A minimal but real MP4 wrapper is not needed for the synthetic path;
	// segments are recorded with their TS bytes only and container facts
	// are derived from the same timing model.
	specs := renditionSpecs()
	for _, r := range specs {
		r.SegmentSec = segDur
		r.FrameRate = frameRate
		r.AudioRate = audioRate
		r.TSFile = filepath.Join("media", r.Name, "stream.ts")
		dir := filepath.Join(mediaDir, r.Name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		var all []byte
		cc := map[int]uint8{}
		for idx := 0; idx < renderSegments; idx++ {
			segStart := int64(idx) * int64(segDur)
			ts := syntheticSegment(segStart, segDur, r.VideoBPS, cc)
			p := filepath.Join(dir, fmt.Sprintf("seg-%03d.ts", idx))
			if err := os.WriteFile(p, ts, 0o644); err != nil {
				return nil, err
			}
			h := hashBytes(ts)
			r.Segments = append(r.Segments, Segment{
				Index: idx, TSFile: relPath(mediaDir, p), TSSize: int64(len(ts)), TSHash: h,
				StartTicks:      segStart * SegmentTimescale / 1000,
				ClaimedDurTicks: int64(segDur) * SegmentTimescale / 1000,
				DurationMS:      int64(segDur), VideoFrames: int(int64(segDur) * frameRate / 1000),
				TimeScale: uint32(SegmentTimescale),
				StartMS:   segStart, EndMS: segStart + int64(segDur),
			})
			all = append(all, ts...)
		}
		pkts := splitTS(all)
		damaged := InjectTS(pkts, opts.Inject, r.Name)
		var tail []byte
		if opts.Inject.Truncated && len(damaged) > 0 {
			tail = damaged[len(damaged)-1][:97]
			damaged = damaged[:len(damaged)-1]
		}
		stream := joinTS(damaged, tail)
		if err := os.WriteFile(filepath.Join(dir, "stream.ts"), stream, 0o644); err != nil {
			return nil, err
		}
		cap := BuildCapture(stream, r.Name, opts.Inject, int64(opts.Seed)+int64(len(r.Name)))
		if err := SaveCapture(CapturePath(filepath.Dir(mediaDir), r.Name), cap); err != nil {
			return nil, err
		}
		m.Renditions = append(m.Renditions, r)
	}
	return m, nil
}

// syntheticSegment emits a transport stream of segMS length with a PAT, a
// PMT, PCR on the video PID, and alternating video/audio payloads.
func syntheticSegment(startMS int64, segMS int, videoBPS int64, cc map[int]uint8) []byte {
	const (
		pmtPID  = 0x1000
		videoID = 0x100
		audioID = 0x101
	)
	var out []byte
	write := func(pid int, pusi bool, payload []byte, pcr *uint64) {
		pkt := make([]byte, 188)
		pkt[0] = 0x47
		pkt[1] = byte(pid>>8) & 0x1F
		if pusi {
			pkt[1] |= 0x40
		}
		pkt[2] = byte(pid)
		c := cc[pid]
		pkt[3] = 0x10 | c&0x0F
		cc[pid] = (c + 1) & 0x0F
		if pcr != nil {
			pkt[3] = 0x30 | c&0x0F
			pkt[4] = 7
			pkt[5] = 0x10
			base := *pcr
			pkt[6] = byte(base >> 25)
			pkt[7] = byte(base >> 17)
			pkt[8] = byte(base >> 9)
			pkt[9] = byte(base >> 1)
			pkt[10] = byte(base<<7) | 0x7E
			pkt[11] = 0
			copy(pkt[12:], payload)
			for i := 12 + len(payload); i < 188; i++ {
				pkt[i] = 0xFF
			}
		} else {
			copy(pkt[4:], payload)
			for i := 4 + len(payload); i < 188; i++ {
				pkt[i] = 0xFF
			}
		}
		out = append(out, pkt...)
	}
	sec := func(tableID byte, ext uint16, body []byte) []byte {
		n := len(body) + 9
		s := make([]byte, 3+n)
		s[0] = tableID
		s[1] = 0xB0 | byte((n>>8)&0x0F)
		s[2] = byte(n)
		binary.BigEndian.PutUint16(s[3:5], ext)
		s[5] = 0xC1
		s[6] = 0
		s[7] = 0
		copy(s[8:], body)
		binary.BigEndian.PutUint32(s[len(s)-4:], psi.CRC32(s[:len(s)-4]))
		return s
	}
	pat := append([]byte{0}, sec(0x00, 1, []byte{
		0x00, 0x01, 0xE0 | byte(pmtPID>>8), byte(pmtPID & 0xFF)})...)
	pmt := append([]byte{0}, sec(0x02, 1, []byte{
		0xE0 | byte(videoID>>8), byte(videoID & 0xFF), 0xF0, 0x00,
		0x1B, 0xE0 | byte(videoID>>8), byte(videoID & 0xFF), 0xF0, 0x00,
		0x0F, 0xE0 | byte(audioID>>8), byte(audioID & 0xFF), 0xF0, 0x00})...)

	// Continuity counters arrive from the caller and persist across
	// segments, so the joined stream has the per-PID sequence a continuous
	// encoder would emit.
	write(psi.PIDPAT, true, pat, nil)
	write(pmtPID, true, pmt, nil)

	// One millisecond of stream per ~14 packets at these rates.
	packets := segMS * 14 / 10
	baseTicks := uint64(startMS) * 90
	payloadLen := 184
	if payloadLen%188 != 0 {
		payloadLen = 176
	}
	for i := 0; i < packets; i++ {
		ts := baseTicks + uint64(i*90*segMS/packets)
		if i%8 == 0 {
			p := ts % (1 << 33)
			write(videoID, true, make([]byte, 176), &p)
			continue
		}
		if i%5 == 0 {
			write(audioID, true, patterned(audioID, i, 176), nil)
			continue
		}
		write(videoID, true, patterned(videoID, i, 176), nil)
	}
	return out
}

// patterned fills a payload with position-dependent bytes so content hashes
// differ between segments and renditions.
func patterned(pid, i, n int) []byte {
	b := make([]byte, n)
	for j := range b {
		b[j] = byte((pid*31 + i*7 + j*3) & 0xFF)
	}
	return b
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
