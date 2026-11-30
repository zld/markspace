// Package synth generates deterministic, self-contained test fixtures.
//
// BuildMP4 writes a minimal but standards-shaped MP4 (ftyp + moov + mdat)
// whose sample tables exactly describe the in-memory tracks, and BuildTrace
// wraps payload chunks in RTP envelopes with simulated arrival times. No
// fixture depends on external files: every byte is derived from the inputs.
package synth

import (
	"bytes"
	"encoding/binary"
	"io"

	"github.com/abema/go-mp4"
	"github.com/pion/rtp"

	"mediakernel/internal/rtpin"
)

// TrackSpec describes one synthetic track.
type TrackSpec struct {
	ID        uint32
	Handler   [4]byte // e.g. "vide", "soun"
	Timescale uint32
	Samples   []SampleSpec
	Keyframes []uint32 // 1-based sample numbers; nil means every frame is key
}

// SampleSpec is one synthetic sample.
type SampleSpec struct {
	Delta uint32 // stts delta in track ticks
	Body  []byte // mdat payload
}

// frameBox wraps payload bytes with an 8-byte box header.
func frameBox(typeName string, children []byte) []byte {
	out := make([]byte, 8+len(children))
	binary.BigEndian.PutUint32(out[0:4], uint32(8+len(children)))
	copy(out[4:8], typeName)
	copy(out[8:], children)
	return out
}

// marshalBox serializes a box payload via go-mp4 and frames the result.
func marshalBox(t mp4.BoxType, payload mp4.IImmutableBox) []byte {
	var buf bytes.Buffer
	if _, err := mp4.Marshal(&buf, payload, mp4.Context{}); err != nil {
		panic(err) // synth inputs are static and always valid
	}
	return frameBox(string(t[:]), buf.Bytes())
}

// laidTrack is a track whose samples have been placed inside mdat.
type laidTrack struct {
	spec       TrackSpec
	chunkStart uint64
	sizes      []uint32
	stts       []mp4.SttsEntry
	duration   uint64
}

// BuildMP4 serializes the tracks into a valid minimal MP4 byte stream. Each
// track uses a single chunk, so one stco entry points at its mdat region.
func BuildMP4(tracks []TrackSpec) ([]byte, error) {
	var mdatPayload bytes.Buffer
	var laidTracks []laidTrack
	for _, tr := range tracks {
		l := laidTrack{spec: tr, chunkStart: uint64(mdatPayload.Len())}
		for _, sm := range tr.Samples {
			l.stts = mergeStts(l.stts, sm.Delta)
			l.sizes = append(l.sizes, uint32(len(sm.Body)))
			mdatPayload.Write(sm.Body)
			l.duration += uint64(sm.Delta)
		}
		laidTracks = append(laidTracks, l)
	}

	var traks bytes.Buffer
	for _, l := range laidTracks {
		tr := l.spec
		var stbl bytes.Buffer
		stbl.Write(marshalBox(mp4.BoxTypeStts(), &mp4.Stts{
			EntryCount: uint32(len(l.stts)), Entries: l.stts,
		}))
		stbl.Write(marshalBox(mp4.BoxTypeStsc(), &mp4.Stsc{
			EntryCount: 1,
			Entries: []mp4.StscEntry{{FirstChunk: 1,
				SamplesPerChunk: uint32(len(tr.Samples)), SampleDescriptionIndex: 1}},
		}))
		stbl.Write(marshalBox(mp4.BoxTypeStsz(), &mp4.Stsz{
			SampleCount: uint32(len(l.sizes)), EntrySize: l.sizes,
		}))
		stbl.Write(marshalBox(mp4.BoxTypeStco(), &mp4.Stco{
			EntryCount: 1, ChunkOffset: []uint32{0}, // patched below
		}))
		if len(tr.Keyframes) > 0 {
			stbl.Write(marshalBox(mp4.BoxTypeStss(), &mp4.Stss{
				EntryCount: uint32(len(tr.Keyframes)), SampleNumber: tr.Keyframes,
			}))
		}
		mdhd := &mp4.Mdhd{Timescale: tr.Timescale, DurationV0: uint32(l.duration),
			Language: [3]byte{0x55, 0xc4}}
		hdlr := &mp4.Hdlr{HandlerType: tr.Handler, Name: string(tr.Handler[:])}
		minf := frameBox("minf", frameBox("stbl", stbl.Bytes()))
		mdiaPayload := bytes.Join([][]byte{
			marshalBox(mp4.BoxTypeMdhd(), mdhd),
			marshalBox(mp4.BoxTypeHdlr(), hdlr),
			minf,
		}, nil)
		mdia := frameBox("mdia", mdiaPayload)
		tkhd := &mp4.Tkhd{
			FullBox:    mp4.FullBox{Flags: [3]byte{0, 0, 7}},
			TrackID:    tr.ID,
			DurationV0: uint32(l.duration),
			Width:      320 << 16,
			Height:     240 << 16,
		}
		trakPayload := append(marshalBox(mp4.BoxTypeTkhd(), tkhd), mdia...)
		traks.Write(frameBox("trak", trakPayload))
	}

	ftyp := frameBox("ftyp", ftypPayload())
	mvhd := marshalBox(mp4.BoxTypeMvhd(), &mp4.Mvhd{
		Timescale: 1000, Rate: 0x00010000, Volume: 0x0100,
	})
	moovPlaceholder := frameBox("moov", append(mvhd, traks.Bytes()...))
	mdatBox := frameBox("mdat", mdatPayload.Bytes())
	mdatPayloadOffset := uint64(len(ftyp)+len(moovPlaceholder)) + 8

	out := bytes.NewBuffer(nil)
	out.Write(ftyp)
	out.Write(patchStco(moovPlaceholder, laidTracks, mdatPayloadOffset))
	out.Write(mdatBox)
	return out.Bytes(), nil
}

// mergeStts appends a delta, coalescing with the previous run when equal.
func mergeStts(entries []mp4.SttsEntry, delta uint32) []mp4.SttsEntry {
	if n := len(entries); n > 0 && entries[n-1].SampleDelta == delta {
		entries[n-1].SampleCount++
		return entries
	}
	return append(entries, mp4.SttsEntry{SampleCount: 1, SampleDelta: delta})
}

func ftypPayload() []byte {
	p := make([]byte, 16)
	copy(p[0:4], "isom")
	binary.BigEndian.PutUint32(p[4:8], 0x200)
	copy(p[8:12], "isom")
	copy(p[12:16], "mp41")
	return p
}

// patchStco rewrites each track's single chunk offset. The stco boxes appear
// in track order inside moov, matching laidTracks order.
func patchStco(moov []byte, tracks []laidTrack, mdatPayloadOffset uint64) []byte {
	out := append([]byte(nil), moov...)
	ti := 0
	for i := 0; i+8+8 <= len(out); i++ {
		if string(out[i+4:i+8]) == "stco" {
			pos := i + 8 + 4 + 4 // header + fullbox + entry_count
			binary.BigEndian.PutUint32(out[pos:pos+4],
				uint32(mdatPayloadOffset+tracks[ti].chunkStart))
			ti++
		}
	}
	return out
}

// TraceSpec controls RTP trace synthesis.
type TraceSpec struct {
	SSRC       uint32
	ClockRate  uint32
	PayloadMTU int    // max RTP payload bytes per envelope
	ArrivalGap uint64 // nanoseconds between in-order envelopes
}

// BuildTrace splits object into MTU-sized RTP envelopes carrying the byte
// offset of each chunk. orderFn may permute sequence indices to simulate
// reordering; nil means in-order. dupIndices lists 1-based envelope numbers
// that are re-emitted to simulate retransmissions.
func BuildTrace(object []byte, spec TraceSpec, orderFn func(n int) []int,
	dupIndices []int, w io.Writer) error {
	if spec.PayloadMTU <= 0 {
		spec.PayloadMTU = 100
	}
	type chunk struct {
		offset uint64
		body   []byte
		seq    uint16
		ts     uint32
	}
	var chunks []chunk
	var off uint64
	seq := uint16(0)
	for off < uint64(len(object)) {
		end := off + uint64(spec.PayloadMTU)
		if end > uint64(len(object)) {
			end = uint64(len(object))
		}
		chunks = append(chunks, chunk{
			offset: off,
			body:   append([]byte(nil), object[off:end]...),
			seq:    seq,
			ts:     uint32(off) * spec.ClockRate / 1000,
		})
		seq++
		off = end
	}
	order := make([]int, len(chunks))
	for i := range order {
		order[i] = i
	}
	if orderFn != nil {
		order = orderFn(len(chunks))
	}
	tw := rtpin.NewTraceWriter(w)
	arrival := uint64(0)
	emit := func(idx int) error {
		c := chunks[idx]
		pkt := &rtp.Packet{
			Header: rtp.Header{
				Version: 2, PayloadType: 96, SequenceNumber: c.seq,
				Timestamp: c.ts, SSRC: spec.SSRC, Marker: true,
			},
			Payload: c.body,
		}
		if err := tw.Write(c.offset, arrival, pkt); err != nil {
			return err
		}
		arrival += spec.ArrivalGap
		return nil
	}
	for _, idx := range order {
		if err := emit(idx); err != nil {
			return err
		}
	}
	for _, d := range dupIndices {
		if d >= 1 && d <= len(chunks) {
			if err := emit(d - 1); err != nil {
				return err
			}
		}
	}
	return nil
}
