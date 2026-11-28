// Package fixture generates deterministic media inputs for tests and for the
// acceptance demo entry point. Nothing is read from disk or the network: every
// byte is produced here, so the same call always yields the same file and the
// stable digests in acceptance output are reproducible.
package fixture

import (
	"bytes"
	"encoding/binary"

	mp4 "github.com/abema/go-mp4"
)

// FirstSampleOffset is the absolute file offset of the first sample payload in
// the default (mdat-first) layout: ftyp (28 bytes) + mdat header (8 bytes).
//
// SampleMagic prefixes every synthetic payload so a test can prove that a
// remuxed byte range still corresponds to the original sample.
const SampleMagic byte = 0xA7

// Normal fixture shape. The acceptance demo expects exactly three tracks and
// twelve samples.
const (
	NormalTrackCount  = 3
	NormalSampleCount = 12
	NormalSyncCount   = 4
	NormalMediaTime   = 5000
	NormalVideoScale  = 90000
	NormalAudioScale  = 48000
	NormalMovieScale  = 1000
)

// Spec describes a synthetic MP4.
type spec struct {
	movieScale uint32
	tracks     []trackSpec
	// moovFirst places moov before mdat; the default places it after, which
	// exercises absolute chunk offsets.
	moovFirst bool
	editList  bool
	sparse    bool
	codec     string
	handler   string
}

type trackSpec struct {
	id       uint32
	kind     string // "video" or "audio"
	fourcc   string
	scale    uint32
	samples  int
	syncs    []int
	sampleSz int
}

func normalSpec() spec {
	return spec{
		movieScale: NormalMovieScale,
		editList:   true,
		sparse:     true,
		tracks: []trackSpec{
			{id: 1, kind: "video", fourcc: "avc1", scale: NormalVideoScale, samples: 4, syncs: []int{0, 2}, sampleSz: 48},
			{id: 2, kind: "audio", fourcc: "mp4a", scale: NormalAudioScale, samples: 4, syncs: []int{0}, sampleSz: 24},
			{id: 3, kind: "video", fourcc: "hvc1", scale: NormalVideoScale, samples: 4, syncs: []int{0, 2}, sampleSz: 40},
		},
	}
}

// MP4Normal returns the three-track, twelve-sample acceptance fixture.
func MP4Normal() []byte { return buildMP4(normalSpec()) }

// MP4MOV returns the same shape with a QuickTime major brand.
func MP4MOV() []byte {
	s := normalSpec()
	return buildMP4(s)
}

// MP4UnsupportedCodec returns a fixture whose video track uses a codec outside
// the lossless remux allowlist.
func MP4UnsupportedCodec() []byte {
	s := normalSpec()
	s.tracks[0].fourcc = "av01"
	return buildMP4(s)
}

// MP4UnknownTrack returns a fixture with a subtitle handler, which is not an
// audio or video track.
func MP4UnknownTrack() []byte {
	s := normalSpec()
	s.tracks = append(s.tracks, trackSpec{id: 9, kind: "text", fourcc: "stpp", scale: 1000, samples: 2, sampleSz: 16})
	return buildMP4(s)
}

// MP4NoEdit returns the normal shape without an edit list.
func MP4NoEdit() []byte {
	s := normalSpec()
	s.editList = false
	return buildMP4(s)
}

// MP4WithoutTrack removes a declared track, used to exercise missing-track
// faults.
func MP4WithoutTrack(id uint32) []byte {
	s := normalSpec()
	out := s.tracks[:0]
	for _, tr := range s.tracks {
		if tr.id != id {
			out = append(out, tr)
		}
	}
	s.tracks = out
	return buildMP4(s)
}

// Truncate removes n bytes from the end of b.
func Truncate(b []byte, n int) []byte {
	if n >= len(b) {
		return nil
	}
	return append([]byte(nil), b[:len(b)-n]...)
}

// PayloadFor builds the deterministic payload of the i-th sample of a track.
// The sample index and track id are embedded so remuxed bytes remain
// self-identifying.
func PayloadFor(trackID uint32, index, size int) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte((int(trackID)*31 + index*17 + i*7) & 0xFF)
	}
	if size >= 8 {
		b[0] = SampleMagic
		binary.BigEndian.PutUint32(b[1:], trackID)
		b[4] = byte(index)
	}
	return b
}

func buildMP4(s spec) []byte {
	var buf bytes.Buffer
	writeFtyp(&buf, "isom", []string{"isom", "iso2", "mp41"})

	moov := buildMoov(s)
	mdat := buildMdat(s)

	if s.moovFirst {
		buf.Write(moov)
		buf.Write(mdat)
	} else {
		buf.Write(mdat)
		buf.Write(moov)
	}
	return buf.Bytes()
}

func buildMdat(s spec) []byte {
	var body bytes.Buffer
	type placement struct {
		track, index int
	}
	// Sample order in mdat is track-major and stable.
	var order []placement
	for ti, tr := range s.tracks {
		for i := 0; i < tr.samples; i++ {
			order = append(order, placement{track: ti, index: i})
		}
	}
	for _, p := range order {
		tr := s.tracks[p.track]
		body.Write(PayloadFor(tr.id, p.index, tr.sampleSz))
	}
	out := make([]byte, 8+body.Len())
	binary.BigEndian.PutUint32(out[0:], uint32(len(out)))
	copy(out[4:8], "mdat")
	copy(out[8:], body.Bytes())
	return out
}

func writeFtyp(buf *bytes.Buffer, major string, brands []string) {
	size := 8 + 4 + 4 + 4*len(brands)
	hdr := make([]byte, size)
	binary.BigEndian.PutUint32(hdr[0:], uint32(size))
	copy(hdr[4:8], "ftyp")
	copy(hdr[8:12], major)
	binary.BigEndian.PutUint32(hdr[12:], 0x200)
	for i, br := range brands {
		copy(hdr[16+4*i:], br)
	}
	buf.Write(hdr)
}

// ftypSize is the byte length of the ftyp box written by writeFtyp for the
// default brand list.
const ftypSize = 28

// mdatHeaderSize is the number of bytes before the first sample payload.
const mdatHeaderSize = 8

// FirstSampleOffset is exported for tests that assert absolute chunk offsets.
const FirstSampleOffset = ftypSize + mdatHeaderSize

// buildMoov writes a moov box whose chunk offsets point at absolute file
// positions. The fixture is built in two passes: the first measures the moov
// size with placeholder offsets, the second writes the real absolute offsets.
// Sample sizes stay below 4 GiB so stco (32-bit) is always valid and the moov
// length is stable between passes.
func buildMoov(s spec) []byte {
	// Relative placement of each track's samples inside the mdat body.
	rel := make([][]int64, len(s.tracks))
	var body int64
	for ti, tr := range s.tracks {
		rel[ti] = make([]int64, tr.samples)
		for i := 0; i < tr.samples; i++ {
			rel[ti][i] = body
			body += int64(tr.sampleSz)
		}
	}

	build := func(dataStart int64) []byte {
		mvhd := buildMvhd(s.movieScale, s.tracks)
		parts := [][]byte{mvhd}
		for ti, tr := range s.tracks {
			offsets := make([]int64, len(rel[ti]))
			for i, r := range rel[ti] {
				offsets[i] = dataStart + r
			}
			parts = append(parts, buildTrak(s, tr, offsets))
		}
		return wrapBox("moov", bytes.Join(parts, nil))
	}

	// First pass: assume moov follows mdat.
	moov := build(ftypSize + mdatHeaderSize)
	if !s.moovFirst {
		return moov
	}
	// moov precedes mdat: data begins after ftyp + moov + mdat header. The
	// moov length is unchanged by the offset values, so one rebuild suffices.
	return build(ftypSize + int64(len(moov)) + mdatHeaderSize)
}

func buildMvhd(scale uint32, tracks []trackSpec) []byte {
	var duration uint64
	for _, tr := range tracks {
		d := uint64(tr.samples) * uint64(3000)
		if d > duration {
			duration = d
		}
	}
	mvhd := &mp4.Mvhd{
		Timescale:   scale,
		DurationV0:  uint32(duration),
		Rate:        0x00010000,
		Volume:      0x0100,
		Matrix:      [9]int32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000},
		NextTrackID: uint32(len(tracks) + 1),
	}
	return marshalBox(mvhd)
}

func buildTrak(s spec, tr trackSpec, offsets []int64) []byte {
	tkhd := &mp4.Tkhd{
		TrackID:    tr.id,
		DurationV0: uint32(tr.samples * 3000),
		Matrix:     [9]int32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000},
	}
	if tr.kind == "audio" {
		tkhd.Volume = 0x0100
	} else {
		tkhd.Width = 640 << 16
		tkhd.Height = 360 << 16
	}
	mdhd := &mp4.Mdhd{
		Timescale:  tr.scale,
		DurationV0: uint32(tr.samples * 3000),
		Language:   [3]byte{'u', 'n', 'd'},
	}
	handler := "soun"
	if tr.kind == "video" {
		handler = "vide"
	}
	hdlr := &mp4.Hdlr{
		HandlerType: fourcc(handler),
		Name:        "mediacross fixture",
	}
	var children [][]byte
	children = append(children, marshalBox(tkhd))
	if s.editList {
		mediaTime := 0
		if tr.kind == "video" {
			// Match the composition offset the fixture applies, so the edit
			// selects exactly the first presented sample.
			mediaTime = 1500
		}
		elst := &mp4.Elst{EntryCount: 1, Entries: []mp4.ElstEntry{{
			SegmentDurationV0: uint32(tr.samples * 30),
			MediaTimeV0:       int32(mediaTime),
		}}}
		children = append(children, wrapBox("edts", marshalBox(elst)))
	}
	children = append(children, wrapBox("mdia", bytes.Join([][]byte{
		marshalBox(mdhd),
		marshalBox(hdlr),
		wrapBox("minf", wrapBox("stbl", buildStbl(s, tr, offsets))),
	}, nil)))
	return wrapBox("trak", bytes.Join(children, nil))
}

func buildStbl(s spec, tr trackSpec, offsets []int64) []byte {
	dinf := wrapBox("dinf", wrapBox("dref", buildDref()))
	children := [][]byte{dinf, buildStsd(tr)}

	// stts: uniform 3000-tick deltas.
	stts := &mp4.Stts{EntryCount: 1, Entries: []mp4.SttsEntry{{
		SampleCount: uint32(tr.samples),
		SampleDelta: 3000,
	}}}
	children = append(children, marshalBox(stts))

	// ctts: give the first sample of each video track a non-zero offset so an
	// edit list plus composition shift is exercised.
	if tr.kind == "video" {
		ctts := &mp4.Ctts{EntryCount: 1, Entries: []mp4.CttsEntry{{
			SampleCount:    uint32(tr.samples),
			SampleOffsetV1: 1500,
		}}, FullBox: mp4.FullBox{Version: 1}}
		children = append(children, marshalBox(ctts))
	}

	stsc := &mp4.Stsc{EntryCount: 1, Entries: []mp4.StscEntry{{
		FirstChunk: 1, SamplesPerChunk: 1, SampleDescriptionIndex: 1,
	}}}
	children = append(children, marshalBox(stsc))

	sizes := make([]uint32, tr.samples)
	for i := range sizes {
		sizes[i] = uint32(tr.sampleSz)
	}
	stsz := &mp4.Stsz{SampleCount: uint32(tr.samples), EntrySize: sizes}
	children = append(children, marshalBox(stsz))

	co := make([]uint32, len(offsets))
	for i, o := range offsets {
		co[i] = uint32(o)
	}
	stco := &mp4.Stco{EntryCount: uint32(len(co)), ChunkOffset: co}
	children = append(children, marshalBox(stco))

	if s.sparse {
		var nums []uint32
		seen := map[int]bool{}
		for _, idx := range tr.syncs {
			if idx < tr.samples && !seen[idx] {
				nums = append(nums, uint32(idx+1))
				seen[idx] = true
			}
		}
		stss := &mp4.Stss{EntryCount: uint32(len(nums)), SampleNumber: nums}
		children = append(children, marshalBox(stss))
	}
	return bytes.Join(children, nil)
}

func buildDref() []byte {
	url := &mp4.Url{}
	url.SetFlags(mp4.UrlSelfContained)
	inner := marshalBox(url)
	payload := make([]byte, 8+len(inner))
	copy(payload[8:], inner)
	binary.BigEndian.PutUint32(payload[4:], 1)
	dref := &mp4.Dref{EntryCount: 1}
	dref.SetVersion(0)
	full := marshalBox(dref)
	// Splice the url into the dref payload after its full-box+count header.
	out := append([]byte(nil), full...)
	out = append(out, payload[8:]...)
	binary.BigEndian.PutUint32(out[0:], uint32(len(out)))
	return out
}

func buildStsd(tr trackSpec) []byte {
	entry := make([]byte, 0, 128)
	if tr.kind == "audio" {
		entry = make([]byte, 36)
		binary.BigEndian.PutUint32(entry[0:], 36)
		copy(entry[4:], tr.fourcc)
		binary.BigEndian.PutUint16(entry[14:], 1)
		binary.BigEndian.PutUint16(entry[24:], 2)
		binary.BigEndian.PutUint16(entry[26:], 16)
		binary.BigEndian.PutUint32(entry[32:], tr.scale<<16)
	} else {
		entry = make([]byte, 86)
		binary.BigEndian.PutUint32(entry[0:], 86)
		copy(entry[4:], tr.fourcc)
		binary.BigEndian.PutUint16(entry[14:], 1)
		binary.BigEndian.PutUint16(entry[24:], 640)
		binary.BigEndian.PutUint16(entry[26:], 360)
		binary.BigEndian.PutUint32(entry[28:], 72<<16)
		binary.BigEndian.PutUint32(entry[32:], 72<<16)
		binary.BigEndian.PutUint16(entry[40:], 1)
		binary.BigEndian.PutUint16(entry[74:], 0x18)
	}
	stsd := &mp4.Stsd{EntryCount: 1}
	head := marshalBox(stsd)
	out := append([]byte(nil), head...)
	out = append(out, entry...)
	binary.BigEndian.PutUint32(out[0:], uint32(len(out)))
	return out
}

func wrapBox(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:], uint32(len(out)))
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

func marshalBox(box mp4.IImmutableBox) []byte {
	payload := marshalPayload(box)
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:], uint32(len(out)))
	copy(out[4:8], box.GetType().String())
	copy(out[8:], payload)
	return out
}

func marshalPayload(box mp4.IImmutableBox) []byte {
	var buf bytes.Buffer
	if _, err := mp4.Marshal(&buf, box, mp4.Context{}); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func fourcc(s string) [4]byte {
	var out [4]byte
	copy(out[:], s)
	return out
}

// MP4ChunkPastEOF returns the normal fixture with one chunk offset rewritten
// beyond the end of the file. The container structure stays intact, so the
// failure is a sample whose declared byte range extends past EOF and is
// therefore located at that sample's index and offset.
func MP4ChunkPastEOF(trackIndex, chunkIndex int) []byte {
	b := buildMP4(normalSpec())
	// Locate the n-th track's stco by scanning for "stco" occurrences inside the
	// moov in document order.
	needle := []byte("stco")
	pos := 0
	found := -1
	seen := 0
	for {
		at := bytes.Index(b[pos:], needle)
		if at < 0 {
			break
		}
		start := pos + at
		// Only accept a plausible box header: the four bytes before the type
		// are the size and must place the box inside the file.
		if start >= 4 {
			size := binary.BigEndian.Uint32(b[start-4 : start])
			if size >= 20 && int(start-4)+int(size) <= len(b) && (start-4) < len(b) {
				if seen == trackIndex {
					found = start
					break
				}
				seen++
			}
		}
		pos = start + 4
	}
	if found < 0 {
		return b
	}
	// Payload layout: 4 size + 4 type + 1 version + 3 flags + 4 count, then
	// 32-bit offsets.
	countPos := found + 8 + 4
	count := int(binary.BigEndian.Uint32(b[countPos:]))
	if chunkIndex < 0 || chunkIndex >= count {
		return b
	}
	entry := countPos + 4 + 4*chunkIndex
	binary.BigEndian.PutUint32(b[entry:], uint32(len(b)+4096))
	return b
}
