package demux

import (
	"encoding/binary"
	"errors"
	"io"
	"math"

	"github.com/pion/rtp"

	"mediacross/internal/clock"
	"mediacross/internal/report"
)

// MPEG-TS and RTP demuxing.
//
// A TS input is parsed streaming: fixed-size packets are read one at a time,
// PAT/PMT are resolved to elementary streams, and PES payloads are retained up
// to Options.MaxSampleSize. Each sample records the absolute byte offset of the
// first TS packet that carried it, so a damaged packet is reported with a
// precise location.
//
// An RTP input is a length-prefixed packet stream produced by a node transfer.
// Its 32-bit timestamps are validated with pion/rtp and expanded with the same
// unique-only unwrapper the MP4 clock path uses.

const (
	tsPacketSize   = 188
	tsSyncByte     = 0x47
	tsPIDPAT       = 0x0000
	tsPIDNull      = 0x1FFF
	tsHeaderSize   = 4
	tsPayloadStart = 0x40
	tsPTSModulus   = int64(1) << 33
)

// tsSample is one PES payload harvested from a PID.
type tsSample struct {
	offset  int64
	data    []byte
	rawPTS  int64
	pts     int64
	hasPTS  bool
	wrapped bool
}

type tsStream struct {
	pid        uint16
	streamType byte
	samples    []tsSample
	current    *tsSample
	unwrap     *clock.Unwrapper
}

// tsStreamTypes maps PMT stream_type values to a codec and kind.
var tsStreamTypes = map[byte]struct {
	codec string
	kind  Kind
}{
	0x1B: {"avc1", KindVideo}, // H.264
	0x24: {"hvc1", KindVideo}, // HEVC
	0x0F: {"mp4a", KindAudio}, // AAC in ADTS
	0x11: {"mp4a", KindAudio}, // AAC in LATM
}

func demuxTS(sec *io.SectionReader, ra io.ReaderAt, size int64, sourceID string, declared Format, opts Options) (*Asset, error) {
	if size < tsPacketSize {
		return nil, report.New(report.StageDemux, report.ClassTruncated,
			"input is %d bytes, shorter than one MPEG-TS packet", size).
			WithSource(sourceID).WithInputOffset(0)
	}
	asset := &Asset{
		SourceID:       sourceID,
		Format:         declared,
		Declared:       declared,
		ra:             ra,
		size:           size,
		opts:           opts,
		MovieTimescale: opts.TSClockHz,
	}
	streams := map[uint16]*tsStream{}
	var pmtPID uint16
	var pmtParsed bool
	var multi report.Multi

	pkt := make([]byte, tsPacketSize)
	off := int64(0)
	for off+tsPacketSize <= size {
		if _, err := sec.Seek(off, io.SeekStart); err != nil {
			return nil, report.New(report.StageDemux, report.ClassIO,
				"cannot seek to TS packet").WithSource(sourceID).WithInputOffset(off).Wrap(err)
		}
		if _, err := io.ReadFull(sec, pkt); err != nil {
			multi.Add(report.New(report.StageDemux, report.ClassTruncated,
				"TS packet is truncated").WithSource(sourceID).WithInputOffset(off).Wrap(err))
			break
		}
		if pkt[0] != tsSyncByte {
			multi.Add(report.New(report.StageDemux, report.ClassCorruptPacket,
				"TS packet has no 0x47 sync byte").WithSource(sourceID).WithInputOffset(off))
			off += tsPacketSize
			continue
		}
		pid := (uint16(pkt[1]&0x1F) << 8) | uint16(pkt[2])
		pusi := pkt[1]&tsPayloadStart != 0
		afc := (pkt[3] >> 4) & 0x03
		payload := pkt[tsHeaderSize:]
		if afc&0x02 != 0 {
			if len(payload) == 0 {
				multi.Add(report.New(report.StageDemux, report.ClassCorruptPacket,
					"adaptation field is missing").WithSource(sourceID).WithInputOffset(off))
				off += tsPacketSize
				continue
			}
			afLen := int(payload[0])
			if 1+afLen > len(payload) {
				multi.Add(report.New(report.StageDemux, report.ClassCorruptPacket,
					"adaptation field length %d exceeds a %d byte packet", afLen, tsPacketSize).
					WithSource(sourceID).WithInputOffset(off))
				off += tsPacketSize
				continue
			}
			payload = payload[1+afLen:]
		}
		if afc&0x01 == 0 || pid == tsPIDNull {
			off += tsPacketSize
			continue
		}
		if pid == tsPIDPAT && pusi {
			if err := parsePAT(payload, &pmtPID); err != nil {
				multi.Add(err.WithSource(sourceID).WithInputOffset(off))
			}
			off += tsPacketSize
			continue
		}
		if pid == pmtPID && pmtPID != 0 && pusi {
			if err := parsePMT(payload, streams); err != nil {
				multi.Add(err.WithSource(sourceID).WithInputOffset(off))
			} else {
				pmtParsed = true
			}
			off += tsPacketSize
			continue
		}
		st, ok := streams[pid]
		if !ok {
			off += tsPacketSize
			continue
		}
		if pusi {
			if err := st.finishCurrent(sourceID, opts, &multi); err != nil {
				return nil, err
			}
			if len(payload) < 9 || payload[0] != 0 || payload[1] != 0 || payload[2] != 1 {
				multi.Add(report.New(report.StageDemux, report.ClassCorruptPacket,
					"PES start code is missing on PID %d", pid).
					WithSource(sourceID).WithInputOffset(off))
				off += tsPacketSize
				continue
			}
			rawPTS, pesLen, err := parsePESHeader(payload)
			if err != nil {
				multi.Add(err.WithSource(sourceID).WithInputOffset(off))
				off += tsPacketSize
				continue
			}
			body := payload[9:]
			if pesLen > 0 && int(pesLen) >= 9 && int(pesLen)-9 < len(body) {
				body = body[:int(pesLen)-9]
			}
			if int64(len(body)) > opts.MaxSampleSize {
				multi.Add(report.New(report.StageDemux, report.ClassSampleTooLarge,
					"PES payload %d exceeds limit %d", len(body), opts.MaxSampleSize).
					WithSource(sourceID).WithInputOffset(off))
				off += tsPacketSize
				continue
			}
			st.current = &tsSample{offset: off, data: append([]byte(nil), body...), rawPTS: rawPTS, hasPTS: true}
		} else if st.current != nil {
			if int64(len(st.current.data))+int64(len(payload)) > opts.MaxSampleSize {
				multi.Add(report.New(report.StageDemux, report.ClassSampleTooLarge,
					"PES payload exceeds limit %d", opts.MaxSampleSize).
					WithSource(sourceID).WithInputOffset(st.current.offset))
				st.current = nil
				off += tsPacketSize
				continue
			}
			st.current.data = append(st.current.data, payload...)
		}
		off += tsPacketSize
	}
	if off < size {
		multi.Add(report.New(report.StageDemux, report.ClassTruncated,
			"%d trailing bytes are shorter than a TS packet", size-off).
			WithSource(sourceID).WithInputOffset(off))
	}
	for _, st := range streams {
		if err := st.finishCurrent(sourceID, opts, &multi); err != nil {
			return nil, err
		}
	}
	if !pmtParsed && len(streams) == 0 {
		multi.Add(report.New(report.StageDemux, report.ClassMissingTrack,
			"no PAT/PMT program was found").WithSource(sourceID))
	}
	if !multi.Empty() {
		return nil, &multi
	}

	asset.Tracks = buildTSTracks(streams, opts)
	if len(asset.Tracks) == 0 {
		return nil, report.New(report.StageDemux, report.ClassMissingTrack,
			"no elementary streams with samples were found").WithSource(sourceID)
	}
	asset.payloads = map[uint32][][]byte{}
	for _, t := range asset.Tracks {
		st := streams[uint16(t.ID)]
		bufs := make([][]byte, len(st.samples))
		for i := range st.samples {
			bufs[i] = st.samples[i].data
		}
		asset.payloads[t.ID] = bufs
	}
	return asset, nil
}

func buildTSTracks(streams map[uint16]*tsStream, opts Options) []*Track {
	var tracks []*Track
	for pid, st := range streams {
		if len(st.samples) == 0 {
			continue
		}
		info, ok := tsStreamTypes[st.streamType]
		if !ok {
			continue
		}
		track := &Track{
			ID:             uint32(pid),
			Kind:           info.kind,
			Codec:          info.codec,
			Timescale:      opts.TSClockHz,
			MovieTimescale: opts.TSClockHz,
			SampleEntry:    synthesizeSampleEntry(info.codec, info.kind, opts.TSClockHz),
		}
		track.Samples = make([]Sample, 0, len(st.samples))
		// Stream timestamps carry an arbitrary absolute base (especially RTP).
		// The presented stream begins at its first timestamp, so samples are
		// rebased to zero while each sample's original value is retained in
		// RawPTS for traceability and reporting.
		basePTS := st.samples[0].pts
		for i := range st.samples {
			s := st.samples[i]
			var dur int64
			if i > 0 {
				dur = s.pts - st.samples[i-1].pts
				if dur < 0 {
					dur = 0
				}
			}
			rel := s.pts - basePTS
			if rel < 0 {
				rel = 0
			}
			track.Samples = append(track.Samples, Sample{
				Index:     i,
				Offset:    s.offset,
				Size:      int64(len(s.data)),
				DTS:       rel,
				PTS:       rel,
				RawPTS:    s.rawPTS,
				Duration:  dur,
				Sync:      true,
				DescIndex: 1,
			})
			if rel+dur > track.Duration {
				track.Duration = rel + dur
			}
		}
		tracks = append(tracks, track)
	}
	sortTracksByID(tracks)
	return tracks
}

func sortTracksByID(tracks []*Track) {
	for i := 1; i < len(tracks); i++ {
		for j := i; j > 0 && tracks[j].ID < tracks[j-1].ID; j-- {
			tracks[j], tracks[j-1] = tracks[j-1], tracks[j]
		}
	}
}

func (st *tsStream) finishCurrent(sourceID string, opts Options, multi *report.Multi) error {
	if st.current == nil {
		return nil
	}
	cur := st.current
	st.current = nil
	if !cur.hasPTS {
		multi.Add(report.New(report.StageClock, report.ClassInvalidTimestamp,
			"PES on PID %d has no presentation timestamp", st.pid).
			WithSource(sourceID).WithInputOffset(cur.offset))
		return nil
	}
	if st.unwrap == nil {
		u, err := clock.NewUnwrapper(uint64(tsPTSModulus), uint64(opts.TSClockHz)*10)
		if err != nil {
			return report.AsFault(err).WithSource(sourceID).WithTrack(uint32(st.pid))
		}
		st.unwrap = u
		st.unwrap.Seed(uint64(cur.rawPTS))
		cur.pts = cur.rawPTS
		st.samples = append(st.samples, *cur)
		return nil
	}
	res, err := st.unwrap.Repair(uint64(cur.rawPTS))
	if err != nil {
		multi.Add(report.AsFault(err).WithSource(sourceID).WithTrack(uint32(st.pid)).
			WithSample(int64(len(st.samples))).WithInputOffset(cur.offset))
		return nil
	}
	cur.pts = res.Fixed
	cur.wrapped = res.Wrapped
	st.samples = append(st.samples, *cur)
	return nil
}

func parsePAT(payload []byte, pmtPID *uint16) *report.Error {
	if len(payload) < 1 {
		return report.New(report.StageDemux, report.ClassCorruptPacket, "PAT packet is empty")
	}
	ptr := int(payload[0])
	if 1+ptr >= len(payload) {
		return report.New(report.StageDemux, report.ClassCorruptPacket, "PAT pointer field exceeds packet")
	}
	payload = payload[1+ptr:]
	if len(payload) < 8 {
		return report.New(report.StageDemux, report.ClassCorruptPacket, "PAT section is too short")
	}
	if payload[0] != 0x00 {
		return report.New(report.StageDemux, report.ClassCorruptPacket,
			"PAT has unexpected table id 0x%02X", payload[0])
	}
	sectionLen := int(binary.BigEndian.Uint16(payload[1:3]) & 0x0FFF)
	if 3+sectionLen > len(payload) {
		return report.New(report.StageDemux, report.ClassCorruptPacket,
			"PAT section length %d exceeds packet", sectionLen)
	}
	end := 3 + sectionLen - 4
	if end < 8 {
		return report.New(report.StageDemux, report.ClassCorruptPacket, "PAT section has no entries")
	}
	for i := 8; i+4 <= end; i += 4 {
		program := binary.BigEndian.Uint16(payload[i:])
		pid := binary.BigEndian.Uint16(payload[i+2:]) & 0x1FFF
		if program != 0 {
			*pmtPID = pid
			return nil
		}
	}
	return report.New(report.StageDemux, report.ClassMissingTrack, "PAT has no program entry")
}

func parsePMT(payload []byte, streams map[uint16]*tsStream) *report.Error {
	if len(payload) < 1 {
		return report.New(report.StageDemux, report.ClassCorruptPacket, "PMT packet is empty")
	}
	ptr := int(payload[0])
	if 1+ptr >= len(payload) {
		return report.New(report.StageDemux, report.ClassCorruptPacket, "PMT pointer field exceeds packet")
	}
	payload = payload[1+ptr:]
	if len(payload) < 12 {
		return report.New(report.StageDemux, report.ClassCorruptPacket, "PMT section is too short")
	}
	if payload[0] != 0x02 {
		return report.New(report.StageDemux, report.ClassCorruptPacket,
			"PMT has unexpected table id 0x%02X", payload[0])
	}
	sectionLen := int(binary.BigEndian.Uint16(payload[1:3]) & 0x0FFF)
	if 3+sectionLen > len(payload) {
		return report.New(report.StageDemux, report.ClassCorruptPacket,
			"PMT section length %d exceeds packet", sectionLen)
	}
	programInfoLen := int(binary.BigEndian.Uint16(payload[10:12]) & 0x0FFF)
	i := 12 + programInfoLen
	end := 3 + sectionLen - 4
	if end > len(payload) {
		end = len(payload)
	}
	for i+5 <= end {
		streamType := payload[i]
		pid := binary.BigEndian.Uint16(payload[i+1:]) & 0x1FFF
		esInfoLen := int(binary.BigEndian.Uint16(payload[i+3:]) & 0x0FFF)
		if _, ok := tsStreamTypes[streamType]; ok {
			if _, exists := streams[pid]; !exists {
				streams[pid] = &tsStream{pid: pid, streamType: streamType}
			}
		}
		i += 5 + esInfoLen
	}
	return nil
}

// parsePESHeader returns the PTS and the declared PES packet length. Marker
// bits are validated; a malformed timestamp is a fault, never guessed.
func parsePESHeader(payload []byte) (pts int64, pesLen uint16, err *report.Error) {
	pesLen = binary.BigEndian.Uint16(payload[4:6])
	flags := payload[7]
	headerLen := int(payload[8])
	if 9+headerLen > len(payload) {
		return 0, 0, report.New(report.StageDemux, report.ClassCorruptPacket,
			"PES header length %d exceeds packet", headerLen)
	}
	if flags&0x80 == 0 {
		return 0, 0, report.New(report.StageClock, report.ClassInvalidTimestamp,
			"PES packet has no PTS flag")
	}
	if headerLen < 5 {
		return 0, 0, report.New(report.StageDemux, report.ClassCorruptPacket,
			"PES PTS field is truncated")
	}
	v, ok := decodePESTimestamp(payload[9:14])
	if !ok {
		return 0, 0, report.New(report.StageClock, report.ClassInvalidTimestamp,
			"PES PTS marker bits are invalid")
	}
	return v, pesLen, nil
}

// decodePESTimestamp decodes a 33-bit PTS with its marker bits checked.
func decodePESTimestamp(b []byte) (int64, bool) {
	if len(b) < 5 {
		return 0, false
	}
	if b[0]&0x01 == 0 || b[2]&0x01 == 0 || b[4]&0x01 == 0 {
		return 0, false
	}
	v := (int64(b[0]>>1)&0x07)<<30 |
		int64(b[1])<<22 |
		(int64(b[2]>>1)&0x7F)<<15 |
		int64(b[3])<<7 |
		(int64(b[4]>>1) & 0x7F)
	return v, true
}

// ParseRTPTimestamps validates the packets with pion/rtp and returns each
// packet's raw 32-bit timestamp in arrival order plus the common SSRC.
func ParseRTPTimestamps(packets [][]byte, sourceID string) ([]uint32, []uint32, uint32, error) {
	if len(packets) == 0 {
		return nil, nil, 0, report.New(report.StageDemux, report.ClassMissingTrack,
			"no RTP packets supplied").WithSource(sourceID)
	}
	stamps := make([]uint32, 0, len(packets))
	seqs := make([]uint32, 0, len(packets))
	var ssrc uint32
	for i, raw := range packets {
		var pkt rtp.Packet
		if err := pkt.Unmarshal(raw); err != nil {
			return nil, nil, 0, report.New(report.StageDemux, report.ClassCorruptPacket,
				"RTP packet %d is invalid: %v", i, err).
				WithSource(sourceID).WithSample(int64(i))
		}
		if i == 0 {
			ssrc = pkt.SSRC
		} else if pkt.SSRC != ssrc {
			return nil, nil, 0, report.New(report.StageDemux, report.ClassCorruptPacket,
				"RTP packet %d has SSRC %d, expected %d", i, pkt.SSRC, ssrc).
				WithSource(sourceID).WithSample(int64(i))
		}
		stamps = append(stamps, pkt.Timestamp)
		seqs = append(seqs, uint32(pkt.SequenceNumber))
	}
	return stamps, seqs, ssrc, nil
}

// RTPBitrateTolerance is how far, in ticks at 90 kHz, a packet may stray from
// the previous one before the RTP timestamp is treated as an ambiguity.
const RTPBitrateTolerance = 90000

// demuxRTP parses a length-prefixed RTP stream, validates its timestamps, and
// expands 32-bit wrap-arounds with the shared unique-only unwrapper.
func demuxRTP(sec *io.SectionReader, ra io.ReaderAt, size int64, sourceID string, declared Format, opts Options) (*Asset, error) {
	packets, offsets, err := readLengthPrefixed(sec, size, sourceID, opts)
	if err != nil {
		return nil, err
	}
	stamps, _, ssrc, err := ParseRTPTimestamps(packets, sourceID)
	if err != nil {
		return nil, err
	}
	u, uerr := clock.NewUnwrapper(1<<32, RTPBitrateTolerance)
	if uerr != nil {
		return nil, report.AsFault(uerr).WithSource(sourceID)
	}
	u.Seed(uint64(stamps[0]))
	basePTS := int64(stamps[0])
	track := &Track{
		ID:             ssrc,
		Kind:           KindVideo,
		Codec:          "hvc1",
		Timescale:      opts.TSClockHz,
		MovieTimescale: opts.TSClockHz,
		SampleEntry:    synthesizeSampleEntry("hvc1", KindVideo, opts.TSClockHz),
	}
	bufs := make([][]byte, len(packets))
	for i := range packets {
		var pkt rtp.Packet
		if err := pkt.Unmarshal(packets[i]); err != nil {
			return nil, report.New(report.StageDemux, report.ClassCorruptPacket,
				"RTP packet %d is invalid: %v", i, err).
				WithSource(sourceID).WithSample(int64(i))
		}
		raw := int64(stamps[i])
		fixed := raw
		if i > 0 {
			res, rerr := u.Repair(uint64(stamps[i]))
			if rerr != nil {
				return nil, report.AsFault(rerr).WithSource(sourceID).
					WithTrack(ssrc).WithSample(int64(i))
			}
			fixed = res.Fixed
		}
		rel := fixed - basePTS
		if rel < 0 {
			rel = 0
		}
		if i > 0 {
			track.Samples[i-1].Duration = rel - track.Samples[i-1].PTS
		}
		track.Samples = append(track.Samples, Sample{
			Index:     i,
			Offset:    offsets[i],
			Size:      int64(len(pkt.Payload)),
			DTS:       rel,
			PTS:       rel,
			RawPTS:    raw,
			Sync:      pkt.Marker || i == 0,
			DescIndex: 1,
		})
		bufs[i] = pkt.Payload
	}
	if n := len(track.Samples); n > 0 && track.Samples[n-1].Duration == 0 {
		if n > 1 {
			track.Samples[n-1].Duration = track.Samples[n-1].PTS - track.Samples[n-2].PTS
		} else {
			track.Samples[n-1].Duration = 3000
		}
	}
	track.Duration = track.Samples[len(track.Samples)-1].PTS - track.Samples[0].PTS
	asset := &Asset{
		SourceID:       sourceID,
		Format:         declared,
		Declared:       declared,
		ra:             ra,
		size:           size,
		opts:           opts,
		MovieTimescale: opts.TSClockHz,
		Tracks:         []*Track{track},
		payloads:       map[uint32][][]byte{ssrc: bufs},
	}
	return asset, nil
}

// readLengthPrefixed reads [uint32 length][packet] records. The record length
// is bounded by MaxSampleSize so a corrupt size cannot cause unbounded reads.
func readLengthPrefixed(sec *io.SectionReader, size int64, sourceID string, opts Options) ([][]byte, []int64, error) {
	var packets [][]byte
	var offsets []int64
	off := int64(0)
	var hdr [4]byte
	for off+4 <= size {
		if _, err := sec.Seek(off, io.SeekStart); err != nil {
			return nil, nil, report.WrapFault(report.StageDemux, report.ClassIO, err).WithSource(sourceID)
		}
		if _, err := io.ReadFull(sec, hdr[:]); err != nil {
			return nil, nil, report.New(report.StageDemux, report.ClassTruncated,
				"RTP record length is truncated").WithSource(sourceID).WithInputOffset(off).Wrap(err)
		}
		n := int64(binary.BigEndian.Uint32(hdr[:]))
		if n == 0 || n > opts.MaxSampleSize {
			return nil, nil, report.New(report.StageDemux, report.ClassCorruptPacket,
				"RTP record length %d is out of range", n).WithSource(sourceID).WithInputOffset(off)
		}
		if off+4+n > size {
			return nil, nil, report.New(report.StageDemux, report.ClassTruncated,
				"RTP record declares %d bytes but only %d remain", n, size-off-4).
				WithSource(sourceID).WithInputOffset(off)
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(sec, buf); err != nil {
			return nil, nil, report.WrapFault(report.StageDemux, report.ClassTruncated, err).
				WithSource(sourceID).WithInputOffset(off)
		}
		packets = append(packets, buf)
		offsets = append(offsets, off)
		off += 4 + n
	}
	if len(packets) == 0 {
		return nil, nil, report.New(report.StageDemux, report.ClassMissingTrack,
			"RTP stream contains no records").WithSource(sourceID)
	}
	if off != size {
		return nil, nil, report.New(report.StageDemux, report.ClassTruncated,
			"%d trailing bytes after the last RTP record", size-off).WithSource(sourceID).WithInputOffset(off)
	}
	return packets, offsets, nil
}

var _ = errors.Is
var _ = math.MaxUint32
