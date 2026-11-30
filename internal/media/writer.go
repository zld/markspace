package media

import (
	"encoding/binary"
	"os"
	"path/filepath"
)

// AudioTrack describes an audio track for fixture generation.
type AudioTrack struct {
	ID           uint32
	Timescale    uint32
	ChannelCount uint16
	SampleRate   uint32
	// Edits is written as an elst; nil means no edts box.
	Edits []Edit
}

// VideoTrack describes a video track for fixture generation.
type VideoTrack struct {
	ID        uint32
	Timescale uint32
	Width     uint16
	Height    uint16
	// Color, when non-empty, writes an nclx colr box with these values.
	Color *ColorNCLX
	// Edits is written as an elst; nil means no edts box.
	Edits []Edit
}

// ColorNCLX is nclx colour metadata.
type ColorNCLX struct {
	Primaries uint16
	Transfer  uint16
	Matrix    uint16
	FullRange bool
}

// Edit is one edit-list entry in movie ticks. MediaTime < 0 marks an empty
// edit segment.
type Edit struct {
	SegmentDuration int64
	MediaTime       int64
	Rate            int16
}

// normalizeEdits maps a zero rate to the identity rate 1.0; an unset rate
// in an Edit literal is common and must not produce a frozen edit.
func normalizeEdits(edits []Edit) []Edit {
	if len(edits) == 0 {
		return nil
	}
	out := make([]Edit, len(edits))
	copy(out, edits)
	for i := range out {
		if out[i].Rate == 0 {
			out[i].Rate = 1
		}
	}
	return out
}

// SampleSpec describes how to lay out one track's samples.
type SampleSpec struct {
	// Count is the number of samples.
	Count int
	// Sizes gives each sample's byte size (len must equal Count).
	Sizes []int
	// Deltas gives each sample's duration in track ticks (len must equal Count).
	Deltas []int
	// Sync marks decodable random-access samples by zero-based index.
	Sync map[int]bool
	// MissingSizes truncates the stsz table to this many entries (0 keeps all).
	MissingSizes int
	// MissingTiming drops this many samples from the stts coverage.
	MissingTiming int
	// BadSyncIndex registers an out-of-range sync sample 1-based number.
	BadSyncIndex int
	// OOBChunkOffset replaces the final chunk offset with this absolute value
	// when non-zero.
	OOBChunkOffset uint64
}

// Media holds encoded fixture bytes and the placement of every sample, so
// callers can compute expected hashes without parsing the file back.
type Media struct {
	Bytes []byte
	// Tracks records sample placement keyed by track id.
	Tracks []PlacedTrack
}

// PlacedTrack lists the absolute byte ranges of one track's samples.
type PlacedTrack struct {
	ID      uint32
	Samples []PlacedSample
}

// PlacedSample is one sample's location and timing.
type PlacedSample struct {
	Index    int
	Offset   int64
	Size     int64
	DTS      int64
	Duration int64
	Sync     bool
}

// BuildAudio writes a self-contained audio-only MP4 file.
func BuildAudio(track AudioTrack, spec SampleSpec) (*Media, error) {
	return build(&track, nil, spec)
}

// BuildVideo writes a self-contained video-only MP4 file.
func BuildVideo(track VideoTrack, spec SampleSpec) (*Media, error) {
	return build(nil, &track, spec)
}

// BuildMuxed writes a file with one audio and one video track sharing the
// same sample spec shape (sizes/deltas are reused per track).
func BuildMuxed(audio AudioTrack, video VideoTrack, spec SampleSpec) (*Media, error) {
	return build(&audio, &video, spec)
}

func build(audio *AudioTrack, video *VideoTrack, spec SampleSpec) (*Media, error) {
	if len(spec.Sizes) != spec.Count || len(spec.Deltas) != spec.Count {
		return nil, errSpec("sizes and deltas must match sample count")
	}
	if spec.Count <= 0 {
		return nil, errSpec("sample count must be positive")
	}

	movieTimescale := uint32(1000)
	var (
		trakBoxes []*Box
		mdatData  []byte
		maxEnd    int64
	)
	// Chunk layout: one chunk per sample keeps the offsets simple and makes
	// out-of-range samples and sparse keyframes easy to reason about.
	type pendingTrack struct {
		box     *Box
		offset  []uint32
		trackID uint32
	}
	var pending []*pendingTrack

	if video != nil {
		trak, offsets, err := buildTrak(trackParams{
			id: video.ID, handler: "vide", timescale: video.Timescale,
			movieTimescale: movieTimescale, spec: spec,
			visual: &visualParams{width: video.Width, height: video.Height, color: video.Color},
			edits:  normalizeEdits(video.Edits),
		}, &mdatData, &maxEnd)
		if err != nil {
			return nil, err
		}
		trakBoxes = append(trakBoxes, trak)
		pending = append(pending, &pendingTrack{box: trak, offset: offsets, trackID: video.ID})
	}
	if audio != nil {
		trak, offsets, err := buildTrak(trackParams{
			id: audio.ID, handler: "soun", timescale: audio.Timescale,
			movieTimescale: movieTimescale, spec: spec,
			audio: &audioParams{channelCount: audio.ChannelCount, sampleRate: audio.SampleRate},
			edits: normalizeEdits(audio.Edits),
		}, &mdatData, &maxEnd)
		if err != nil {
			return nil, err
		}
		trakBoxes = append(trakBoxes, trak)
		pending = append(pending, &pendingTrack{box: trak, offset: offsets, trackID: audio.ID})
	}

	ftyp := NewBox("ftyp")
	ftyp.Payload = Concat([]byte("isom"), U32(512),
		[]byte("isom"), []byte("iso2"), []byte("mp41"))
	mdat := NewBox("mdat")
	mdat.Payload = mdatData

	// Compute the absolute chunk offsets: moov precedes mdat, so we must
	// know moov's size before placing mdat. Build moov with placeholder
	// offsets, measure, patch, and re-measure until the size is stable.
	moov := func(offsets [][]uint32) *Box {
		mvhd := FullBox("mvhd", 0, 0, Concat(
			U32(0), U32(0), U32(movieTimescale), U32(uint32(maxEnd+1000)),
			U32(0x00010000), U16(0x0100), U16(0), U32(0), U32(0),
			matrix(), U64(0), U64(0), U64(0), U64(0), U64(0), U64(0),
			U32(1+(uint32(len(trakBoxes)))),
		))
		moovBox := Container("moov").Add(mvhd)
		for i, tr := range trakBoxes {
			applyOffsets(tr, offsets[i])
			moovBox.Add(tr)
		}
		return moovBox
	}

	zero := make([][]uint32, len(trakBoxes))
	for i := range zero {
		zero[i] = make([]uint32, spec.Count)
	}
	moovBytes := moov(zero).Bytes()
	moovSize := len(moovBytes)
	mdatStart := len(ftyp.Bytes()) + moovSize + 8

	real := make([][]uint32, len(trakBoxes))
	for i, pt := range pending {
		real[i] = make([]uint32, len(pt.offset))
		for j, rel := range pt.offset {
			real[i][j] = uint32(int64(mdatStart) + int64(rel))
		}
	}
	if spec.OOBChunkOffset != 0 && len(real) > 0 && len(real[0]) > 0 {
		real[0][len(real[0])-1] = uint32(spec.OOBChunkOffset)
	}
	moovBytes = moov(real).Bytes()
	if len(moovBytes) != moovSize {
		// Offsets are fixed width, so the size is stable; guard anyway.
		return nil, errSpec("moov size changed while patching chunk offsets")
	}

	var out []byte
	out = append(out, ftyp.Bytes()...)
	out = append(out, moovBytes...)
	out = append(out, mdat.Bytes()...)

	media := &Media{Bytes: out}
	for i, pt := range pending {
		placed := PlacedTrack{ID: pt.trackID}
		dts := int64(0)
		for j, rel := range real[i] {
			placed.Samples = append(placed.Samples, PlacedSample{
				Index:    j,
				Offset:   int64(rel),
				Size:     int64(spec.Sizes[j]),
				DTS:      dts,
				Duration: int64(spec.Deltas[j]),
				Sync:     spec.Sync[j],
			})
			dts += int64(spec.Deltas[j])
		}
		media.Tracks = append(media.Tracks, placed)
	}
	return media, nil
}

func matrix() []byte {
	vals := []int32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000}
	var out []byte
	for _, v := range vals {
		out = append(out, U32(uint32(v))...)
	}
	return out
}

type visualParams struct {
	width, height uint16
	color         *ColorNCLX
}

type audioParams struct {
	channelCount uint16
	sampleRate   uint32
}

type trackParams struct {
	id             uint32
	handler        string
	timescale      uint32
	movieTimescale uint32
	spec           SampleSpec
	visual         *visualParams
	audio          *audioParams
	edits          []Edit
}

// buildTrak creates the trak box and appends sample bytes to mdatData,
// returning the chunk offsets relative to mdat's payload start.
func buildTrak(p trackParams, mdatData *[]byte, maxEnd *int64) (*Box, []uint32, error) {
	trak := Container("trak")
	ids := p.id

	tkhdPayload := Concat(
		U32(0), U32(0), U32(ids), U32(0), U32(uint32(*maxEnd+1000)),
		U32(0), U32(0), U16(0), U16(0), U16(0), U16(0),
		matrix(), U32(uint32(p.visual.widthOrZero())<<16), U32(uint32(p.visual.heightOrZero())<<16),
	)
	flags := uint32(0x000007) // enabled | in movie | in preview
	tkhd := FullBox("tkhd", 0, flags, tkhdPayload)
	trak.Add(tkhd)

	if len(p.edits) > 0 {
		entries := make([]byte, 0, len(p.edits)*12)
		for _, e := range p.edits {
			entries = append(entries, U32(uint32(e.SegmentDuration))...)
			entries = append(entries, U32(uint32(e.MediaTime))...)
			entries = append(entries, U16(uint16(e.Rate))...)
			entries = append(entries, U16(0)...)
		}
		elst := FullBox("elst", 0, 0, Concat(U32(uint32(len(p.edits))), entries))
		trak.Add(Container("edts").Add(elst))
	}

	// mdhd duration is the sum of sample deltas in track ticks, unless an
	// edit list shifts the presentation; fixtures keep media duration raw.
	var mediaDuration int64
	for _, d := range p.spec.Deltas {
		mediaDuration += int64(d)
	}
	mdhd := FullBox("mdhd", 0, 0, Concat(
		U32(0), U32(0), U32(p.timescale), U32(uint32(mediaDuration)),
		U16(0x55c4), U16(0),
	))
	hdlr := FullBox("hdlr", 0, 0, Concat(
		U32(0), []byte(p.handler), U32(0), U32(0), U32(0),
		[]byte("medialab fixture"), []byte{0},
	))

	var stsdEntry *Box
	if p.audio != nil {
		stsdEntry = buildMp4a(p.audio)
	} else {
		stsdEntry = buildAvc1(p.visual)
	}
	stsd := FullBox("stsd", 0, 0, Concat(U32(1), stsdEntry.Bytes()))

	// stts with one run per distinct delta, in order.
	var sttsPayload []byte
	var sttsEntries uint32
	i := 0
	for i < len(p.spec.Deltas) {
		j := i
		for j < len(p.spec.Deltas) && p.spec.Deltas[j] == p.spec.Deltas[i] {
			j++
		}
		run := j - i
		if p.spec.MissingTiming > 0 && run > p.spec.MissingTiming {
			run -= p.spec.MissingTiming
			p.spec.MissingTiming = 0
			if run == 0 {
				i = j
				continue
			}
		}
		sttsPayload = append(sttsPayload, U32(uint32(run))...)
		sttsPayload = append(sttsPayload, U32(uint32(p.spec.Deltas[i]))...)
		sttsEntries++
		i = j
	}
	stts := FullBox("stts", 0, 0, Concat(U32(sttsEntries), sttsPayload))

	// stsc: one chunk per sample.
	stsc := FullBox("stsc", 0, 0, Concat(U32(1), U32(1), U32(1), U32(1)))

	// stsz: either a constant size or an explicit table.
	sizeCount := len(p.spec.Sizes)
	if p.spec.MissingSizes > 0 && p.spec.MissingSizes < sizeCount {
		sizeCount = p.spec.MissingSizes
	}
	fixed := uint32(0)
	same := true
	for _, s := range p.spec.Sizes {
		if uint32(s) != uint32(p.spec.Sizes[0]) {
			same = false
			break
		}
	}
	if p.spec.MissingSizes > 0 {
		// A truncated table can only be expressed with per-sample sizes.
		same = false
	}
	var szPayload []byte
	if same {
		fixed = uint32(p.spec.Sizes[0])
	} else {
		for _, s := range p.spec.Sizes[:sizeCount] {
			szPayload = append(szPayload, U32(uint32(s))...)
		}
	}
	stsz := FullBox("stsz", 0, 0, Concat(U32(fixed), U32(uint32(p.spec.Count)), szPayload))

	// stss: only decodable random-access samples, 1-based.
	syncNumbers := make([]uint32, 0, len(p.spec.Sync))
	for idx := range p.spec.Sync {
		syncNumbers = append(syncNumbers, uint32(idx+1))
	}
	sortUint32(syncNumbers)
	var stss *Box
	if len(syncNumbers) > 0 {
		numbers := syncNumbers
		count := len(numbers)
		if p.spec.BadSyncIndex > 0 {
			numbers = append(numbers, uint32(p.spec.BadSyncIndex))
			count++
		}
		payload := make([]byte, 0, len(numbers)*4)
		for _, n := range numbers {
			payload = append(payload, U32(n)...)
		}
		stss = FullBox("stss", 0, 0, Concat(U32(uint32(count)), payload))
	}

	// Place sample bytes contiguously in mdat and record one chunk each.
	offsets := make([]uint32, 0, p.spec.Count)
	for i, size := range p.spec.Sizes {
		offsets = append(offsets, uint32(len(*mdatData)))
		sample := make([]byte, size)
		// Deterministic, content-addressable filler: sample index in the
		// first bytes, the rest a simple pattern derived from the track.
		binary.BigEndian.PutUint32(sample[:4], uint32(i))
		copy(sample[4:], pattern(p.id, i, size-4))
		*mdatData = append(*mdatData, sample...)
	}
	end := int64(len(*mdatData))
	if end > *maxEnd {
		*maxEnd = end
	}

	stcoPayload := make([]byte, 0, len(offsets)*4)
	for _, o := range offsets {
		stcoPayload = append(stcoPayload, U32(o)...)
	}
	stco := FullBox("stco", 0, 0, Concat(U32(uint32(len(offsets))), stcoPayload))

	stbl := Container("stbl")
	stbl.Add(stsd, stts, stsc, stsz)
	if stss != nil {
		stbl.Add(stss)
	}
	stbl.Add(stco)
	var minf *Box
	if p.audio != nil {
		smhd := FullBox("smhd", 0, 0, Concat(U16(0), U16(0)))
		minf = Container("minf").Add(smhd, stbl)
	} else {
		vmhd := FullBox("vmhd", 0, 1, Concat(U16(0), U16(0), U16(0), U16(0)))
		minf = Container("minf").Add(vmhd, stbl)
	}
	mdia := Container("mdia").Add(mdhd, hdlr, minf)
	trak.Add(mdia)
	return trak, offsets, nil
}

func (v *visualParams) widthOrZero() uint16 {
	if v == nil {
		return 0
	}
	return v.width
}

func (v *visualParams) heightOrZero() uint16 {
	if v == nil {
		return 0
	}
	return v.height
}

func buildAvc1(v *visualParams) *Box {
	width, height := uint16(0), uint16(0)
	var color *ColorNCLX
	if v != nil {
		width, height, color = v.width, v.height, v.color
	}
	payload := Concat(
		[]byte{0, 0, 0, 0, 0, 0}, U16(1), // reserved, data_reference_index
		U16(0), U16(0), U32(0), U32(0), U32(0), U16(width), U16(height),
		U32(0x00480000), U32(0x00480000), U32(0), U16(1),
		make([]byte, 32), U16(0x0018), U16(0xffff),
	)
	entry := NewBox("avc1")
	entry.Payload = payload
	avcC := NewBox("avcC")
	avcC.Payload = []byte{1, 0x64, 0, 0x1f, 0xff, 0xe0, 0, 0, 0}
	entry.Add(avcC)
	if color != nil {
		rangeFlag := uint8(0)
		if color.FullRange {
			rangeFlag = 0x80
		}
		colr := NewBox("colr")
		colr.Payload = Concat(
			[]byte("nclx"), U16(color.Primaries), U16(color.Transfer), U16(color.Matrix), U8(rangeFlag), U8(0),
		)
		entry.Add(colr)
	}
	return entry
}

func buildMp4a(a *audioParams) *Box {
	entry := NewBox("mp4a")
	entry.Payload = Concat(
		[]byte{0, 0, 0, 0, 0, 0}, U16(1),
		U16(0), U16(0), U32(0),
		U16(a.channelCount), U16(16), U16(0), U16(0),
		U32(a.sampleRate<<16),
	)
	esds := FullBox("esds", 0, 0, esdsPayload(0x40, a.channelCount))
	entry.Add(esds)
	return entry
}

// esdsPayload builds a minimal MPEG-4 descriptor chain: ES descriptor with
// a DecoderConfig descriptor carrying the audio object type.
func esdsPayload(oti uint8, channelCount uint16) []byte {
	// DecSpecificInfo: AAC-LC, 44.1 kHz index 4, 2 channels.
	specific := []byte{0x12, 0x10}
	decSpecific := descriptor(0x05, specific)
	decoderConfig := descriptor(0x04, Concat(
		[]byte{oti},
		[]byte{0x15},             // streamType audio (5) << 2 | upstream 0 | reserved 1
		[]byte{0x00, 0x00, 0x00}, // buffer size
		U32(128000), U32(128000),
		decSpecific,
	))
	es := descriptor(0x03, Concat(U16(1), []byte{0x00}, decoderConfig, descriptor(0x06, []byte{0x02})))
	_ = channelCount
	return es
}

func descriptor(tag byte, body []byte) []byte {
	// Sizes use the 4-byte expanded form for determinism.
	return Concat([]byte{tag, 0x80, 0x80, 0x80, byte(len(body))}, body)
}

// applyOffsets rewrites the stco payload inside trak with absolute chunk
// offsets. Fixtures place one chunk per sample.
func applyOffsets(trak *Box, offsets []uint32) {
	var stco *Box
	var walk func(b *Box)
	walk = func(b *Box) {
		if b.Type == "stco" {
			stco = b
			return
		}
		for _, c := range b.Children {
			walk(c)
		}
	}
	walk(trak)
	if stco == nil {
		return
	}
	entries := make([]byte, 0, len(offsets)*4)
	for _, o := range offsets {
		entries = append(entries, U32(o)...)
	}
	stco.Payload = Concat(stco.Payload[:4], U32(uint32(len(offsets))), entries)
}

func pattern(id uint32, index, size int) []byte {
	if size <= 0 {
		return nil
	}
	out := make([]byte, size)
	seed := id*2654435761 + uint32(index)*40503
	for i := range out {
		seed = seed*1664525 + 1013904223
		out[i] = byte(seed >> 24)
	}
	return out
}

func sortUint32(v []uint32) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j] < v[j-1]; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

type specError string

func (e specError) Error() string { return string(e) }

func errSpec(msg string) error { return specError(msg) }

// WriteFile writes media to path, creating parent directories.
func (m *Media) WriteFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, m.Bytes, 0o644)
}
