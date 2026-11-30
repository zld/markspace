package fixture

import (
	"encoding/binary"
	"os"
	"path/filepath"

	"github.com/pion/rtp"

	"regress/internal"
	ing "regress/internal/rtp"
)

// StreamSpec describes a synthetic RTP publish stream: a video track at
// 90 kHz and an audio track at 48 kHz, calibrated by one RTCP sender report
// each. Timing is expressed in nanoseconds and converted through the track
// clock so the fixture stays independent of any wall clock.
type StreamSpec struct {
	VideoSSRC   uint32
	AudioSSRC   uint32
	OriginNanos int64 // shared timeline instant of RTP timestamp 0

	VideoPackets   int
	VideoFrameNanos int64 // spacing between video packets
	VideoBytes     int

	AudioPackets  int
	AudioFrameNanos int64
	AudioBytes    int

	// AudioRate overrides the audio RTP clock (default 48000).
	AudioRate uint32
}

// DefaultStream is the good-case stream: 3 seconds of 30 fps video and 48 kHz
// audio, both anchored at the same origin.
func DefaultStream() StreamSpec {
	return StreamSpec{
		VideoSSRC:       0x11111111,
		AudioSSRC:       0x22222222,
		OriginNanos:     1_700_000_000_000_000_000,
		VideoPackets:    90,
		VideoFrameNanos: 33_333_333,
		VideoBytes:      200,
		AudioPackets:    150,
		AudioFrameNanos: 20_000_000,
		AudioBytes:      40,
		AudioRate:       48000,
	}
}

// DamagedStream is derived from the good stream by dropping, duplicating,
// reordering packets and appending truncated records.
type DamagedStream struct {
	Spec StreamSpec
	// DropEvery drops every Nth video packet (0 disables).
	DropEvery int
	// DuplicateEvery duplicates every Nth audio packet (0 disables).
	DuplicateEvery int
	// ReorderSwap swaps the first two video packets out of order.
	ReorderSwap bool
	// Truncate appends a header-only record and a body-short record.
	Truncate bool
	// BadTimebase adds a second RTCP report with an invalid clock mapping.
	BadTimebase bool
}

// DefaultDamaged is the damaged demo stream.
func DefaultDamaged() DamagedStream {
	return DamagedStream{
		Spec:           DefaultStream(),
		DropEvery:      7,
		DuplicateEvery: 5,
		ReorderSwap:    true,
		Truncate:       true,
		BadTimebase:    false,
	}
}

// Record is one framed input record.
type Record struct {
	Type    ing.RecordType
	Payload []byte
}

// EncodeRecords renders records in the reader's framing.
func EncodeRecords(recs []Record) []byte {
	var out []byte
	for _, r := range recs {
		out = append(out, byte(r.Type))
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(r.Payload)))
		out = append(out, l[:]...)
		out = append(out, r.Payload...)
	}
	return out
}

// rtpPacket builds and marshals one RTP packet.
func rtpPacket(ssrc uint32, seq uint16, ts uint32, marker bool, size int) []byte {
	payload := make([]byte, size)
	seed := uint32(ssrc)*2654435761 + uint32(seq)*97
	for i := range payload {
		seed = seed*1664525 + 1013904223
		payload[i] = byte(seed >> 24)
	}
	p := &rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			Marker:         marker,
			PayloadType:    96,
			SequenceNumber: seq,
			Timestamp:      ts,
			SSRC:           ssrc,
		},
		Payload: payload,
	}
	b, err := p.Marshal()
	if err != nil {
		panic(err)
	}
	return b
}

// senderReport builds one RTCP sender report for ssrc anchored at origin:
// version 2, sender report type, six 32-bit words after the common header.
func senderReport(ssrc uint32, rtpTime uint32, originNanos int64) []byte {
	b := make([]byte, 28)
	b[0] = 0x80        // version 2, no report blocks
	b[1] = 200         // sender report
	binary.BigEndian.PutUint16(b[2:], 6)
	binary.BigEndian.PutUint32(b[4:], ssrc)
	binary.BigEndian.PutUint64(b[8:], ing.NanosToNTP(originNanos))
	binary.BigEndian.PutUint32(b[16:], rtpTime)
	// packet count, octet count remain zero
	return b
}

// Timeline translates a nanosecond offset from the origin into a tick count
// at rate/den.
func ticksFor(offsetNs int64, num, den int64) uint32 {
	r, err := core.NewRational(num, den)
	if err != nil {
		panic(err)
	}
	t, err := r.FromNanos(offsetNs)
	if err != nil {
		panic(err)
	}
	return uint32(t)
}

// BuildStream renders the good stream: RTCP first, then interleaved RTP in
// arriving order, one record per packet.
func BuildStream(spec StreamSpec) ([]Record, error) {
	audioRate := spec.AudioRate
	if audioRate == 0 {
		audioRate = 48000
	}
	var recs []Record
	recs = append(recs,
		Record{Type: ing.RecordRTCP, Payload: senderReport(spec.VideoSSRC, 0, spec.OriginNanos)},
		Record{Type: ing.RecordRTCP, Payload: senderReport(spec.AudioSSRC, 0, spec.OriginNanos)},
	)
	type packet struct {
		at   int64
		rec  Record
	}
	var merged []packet
	for i := 0; i < spec.VideoPackets; i++ {
		off := int64(i) * spec.VideoFrameNanos
		merged = append(merged, packet{at: off, rec: Record{
			Type: ing.RecordRTP,
			Payload: rtpPacket(spec.VideoSSRC, uint16(i), ticksFor(off, 90000, 1), true, spec.VideoBytes),
		}})
	}
	for i := 0; i < spec.AudioPackets; i++ {
		off := int64(i) * spec.AudioFrameNanos
		merged = append(merged, packet{at: off, rec: Record{
			Type: ing.RecordRTP,
			Payload: rtpPacket(spec.AudioSSRC, uint16(i), ticksFor(off, int64(audioRate), 1), true, spec.AudioBytes),
		}})
	}
	// Stable merge by arrival time; ties keep video before audio.
	for i := 1; i < len(merged); i++ {
		for j := i; j > 0 && merged[j].at < merged[j-1].at; j-- {
			merged[j], merged[j-1] = merged[j-1], merged[j]
		}
	}
	for _, p := range merged {
		recs = append(recs, p.rec)
	}
	return recs, nil
}

// BuildDamaged renders the damaged stream: reordering, duplication, loss,
// dropped packets beyond the reorder window, and truncated trailing records.
func BuildDamaged(d DamagedStream) ([]Record, error) {
	recs, err := BuildStream(d.Spec)
	if err != nil {
		return nil, err
	}
	if d.BadTimebase {
		// A sender report whose SSRC has no RTP packets: a mapping that
		// cannot be associated with any track.
		recs = append(recs, Record{Type: ing.RecordRTCP,
			Payload: senderReport(0xdeadbeef, 0, d.Spec.OriginNanos)})
	}
	if d.ReorderSwap {
		recs = swapFirstTwoVideo(recs, d.Spec.VideoSSRC)
	}
	if d.DuplicateEvery > 0 {
		recs = duplicateAudio(recs, d.Spec.AudioSSRC, d.DuplicateEvery)
	}
	if d.DropEvery > 0 {
		recs = dropVideo(recs, d.Spec.VideoSSRC, d.DropEvery)
	}

	return recs, nil
}

func findRTP(recs []Record, ssrc uint32) []int {
	var out []int
	for i, r := range recs {
		if r.Type != ing.RecordRTP || len(r.Payload) < 12 {
			continue
		}
		if binary.BigEndian.Uint32(r.Payload[8:12]) == ssrc {
			out = append(out, i)
		}
	}
	return out
}

func swapFirstTwoVideo(recs []Record, ssrc uint32) []Record {
	idx := findRTP(recs, ssrc)
	if len(idx) < 2 {
		return recs
	}
	a, b := idx[0], idx[1]
	recs[a], recs[b] = recs[b], recs[a]
	return recs
}

func duplicateAudio(recs []Record, ssrc uint32, every int) []Record {
	idx := findRTP(recs, ssrc)
	dups := make(map[int]bool)
	for k, i := range idx {
		if k > 0 && k%every == 0 {
			dups[i] = true
		}
	}
	var out []Record
	for i, r := range recs {
		out = append(out, r)
		if dups[i] {
			cp := Record{Type: r.Type, Payload: append([]byte(nil), r.Payload...)}
			out = append(out, cp)
		}
	}
	return out
}

func dropVideo(recs []Record, ssrc uint32, every int) []Record {
	idx := findRTP(recs, ssrc)
	drop := make(map[int]bool)
	for k, i := range idx {
		if k > 0 && k%every == 0 {
			drop[i] = true
		}
	}
	var out []Record
	for i, r := range recs {
		if drop[i] {
			continue
		}
		out = append(out, r)
	}
	return out
}

// WriteStream writes the encoded good stream plus manifest and media.
func WriteStream(dir string, specs ...StreamSpec) (string, error) {
	spec := DefaultStream()
	if len(specs) > 0 {
		spec = specs[0]
	}
	recs, err := BuildStream(spec)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "stream.rec")
	if err := os.WriteFile(path, EncodeRecords(recs), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// WriteDamagedStream writes the damaged encoded stream.
func WriteDamagedStream(dir string) (string, error) {
	recs, err := BuildDamaged(DefaultDamaged())
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	data := EncodeRecords(recs)
	if DefaultDamaged().Truncate {
		// A body-short record: declares 4096 payload bytes but supplies
		// only a header, so the reader stops and reports the offset.
		var hdr [5]byte
		hdr[0] = byte(ing.RecordRTP)
		hdr[1], hdr[2], hdr[3], hdr[4] = 0x00, 0x00, 0x10, 0x00
		data = append(data, hdr[:]...)
		data = append(data, 0x80, 0x60)
	}
	path := filepath.Join(dir, "damaged.rec")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

