package fixture

import (
	"errors"
	"math/rand"
)

// MP4Options configures GenerateMP4.
type MP4Options struct {
	// Tracks are written in order under moov.
	Tracks []TrackSpec
	// VFR makes video samples use a variable duration cadence.
	VFR bool
	// Seed seeds payload generation, keeping files reproducible.
	Seed int64
	// Fragmented emits moof/mdat pairs instead of one stbl sample table.
	Fragmented bool
	// StartWithMoov places moov before mdat (progressive only). Default
	// false writes mdat first.
	StartWithMoov bool
	// FragmentFrames is the number of samples per moof when fragmented.
	FragmentFrames int
	// TruncateAfterBytes, when positive, cuts the output to that many
	// bytes to exercise truncation handling.
	TruncateAfterBytes int
}

// ErrNoTracks is returned when no track spec is supplied.
var ErrNoTracks = errors.New("fixture: at least one track is required")

// GenerateMP4 builds a complete MP4 (progressive or fragmented) from the
// options and returns its bytes. The result is deterministic for a seed.
func GenerateMP4(opts MP4Options) ([]byte, error) {
	specs := make([]TrackSpec, 0, len(opts.Tracks))
	for _, s := range opts.Tracks {
		n, err := s.validate()
		if err != nil {
			return nil, err
		}
		specs = append(specs, n)
	}
	if len(specs) == 0 {
		return nil, ErrNoTracks
	}
	var out []byte
	if opts.Fragmented {
		out = generateFragmented(opts, specs)
	} else {
		out = generateProgressive(opts, specs)
	}
	if opts.TruncateAfterBytes > 0 && len(out) > opts.TruncateAfterBytes {
		out = out[:opts.TruncateAfterBytes]
	}
	return out, nil
}

// stblTables holds one track's expanded sample tables.
type stblTables struct {
	spec      TrackSpec
	sizes     []uint32
	durations []uint32
	offsets   []uint64
	keyframes []uint32 // one-based sync sample numbers
	stts      []uint32 // flat count,delta pairs
}

// expandTables computes per-sample durations, sizes, keyframes and (when
// mdatStart is meaningful) byte offsets. It consumes r deterministically.
func expandTables(specs []TrackSpec, vfr bool, mdatStart uint64, r *rand.Rand) ([]stblTables, []byte) {
	tables := make([]stblTables, len(specs))
	var payload []byte
	pos := mdatStart
	for i, spec := range specs {
		durs := vfrDurations(spec, vfr && spec.Kind == "video")
		std := &stblTables{spec: spec, durations: durs}
		std.sizes = make([]uint32, spec.Frames)
		std.offsets = make([]uint64, spec.Frames)
		for f := 0; f < spec.Frames; f++ {
			std.sizes[f] = spec.SampleSize
			std.offsets[f] = pos + uint64(len(payload))
			payload = append(payload, samplePayload(r, spec.SampleSize)...)
			if spec.keyframe(f) {
				std.keyframes = append(std.keyframes, uint32(f+1))
			}
		}
		std.stts = compressStts(durs)
		tables[i] = *std
	}
	return tables, payload
}

// compressStts run-length encodes durations into flat count,delta pairs.
func compressStts(durs []uint32) []uint32 {
	var out []uint32
	for i := 0; i < len(durs); {
		j := i + 1
		for j < len(durs) && durs[j] == durs[i] {
			j++
		}
		out = append(out, uint32(j-i), durs[i])
		i = j
	}
	return out
}

func generateProgressive(opts MP4Options, specs []TrackSpec) []byte {
	ftyp := buildFtyp()
	// Pass 1: build moov with zero offsets to learn its exact size, using a
	// fresh RNG so payload generation in pass 2 is identical.
	t1, _ := expandTables(specs, opts.VFR, 0, rand.New(rand.NewSource(opts.Seed)))
	probe := buildMoov(specs, t1, opts, false)
	var mdatStart uint64
	if opts.StartWithMoov {
		mdatStart = uint64(len(ftyp) + len(probe) + 8)
	} else {
		mdatStart = uint64(len(ftyp) + 8)
	}
	t2, payload := expandTables(specs, opts.VFR, mdatStart, rand.New(rand.NewSource(opts.Seed)))
	moov := buildMoov(specs, t2, opts, false)
	mdat := mdatOf(payload)
	if opts.StartWithMoov {
		return concat(ftyp, moov, mdat)
	}
	return concat(ftyp, mdat, moov)
}

func generateFragmented(opts MP4Options, specs []TrackSpec) []byte {
	perFragment := opts.FragmentFrames
	if perFragment <= 0 {
		perFragment = 10
	}
	// Fragmented files keep an empty stbl; samples live in moof boxes.
	moov := buildMoov(specs, nil, opts, true)
	out := concat(buildFtyp(), moov)
	seq := uint32(1)
	maxFrames := 0
	for _, spec := range specs {
		if spec.Frames > maxFrames {
			maxFrames = spec.Frames
		}
	}
	r := rand.New(rand.NewSource(opts.Seed))
	for base := 0; base < maxFrames; base += perFragment {
		for _, spec := range specs {
			if base >= spec.Frames {
				continue
			}
			end := base + perFragment
			if end > spec.Frames {
				end = spec.Frames
			}
			out = append(out, buildFragment(r, opts, spec, base, end, seq)...)
			seq++
		}
	}
	return out
}

// buildFragment builds one moof+mdat pair covering frames [base,end).
func buildFragment(r *rand.Rand, opts MP4Options, spec TrackSpec, base, end int, seq uint32) []byte {
	durs := vfrDurations(spec, opts.VFR && spec.Kind == "video")
	var decodeBase uint64
	for i := 0; i < base; i++ {
		decodeBase += uint64(durs[i])
	}
	frames := end - base
	type entry struct {
		dur   uint32
		size  uint32
		flags uint32
	}
	entries := make([]entry, frames)
	payload := make([]byte, 0, frames*int(spec.SampleSize))
	for i := 0; i < frames; i++ {
		flags := uint32(0x01010000) // sample_depends_on=1 (not I)
		if spec.keyframe(base + i) {
			flags = 0x02000000 // sample_depends_on=2 (I)
		}
		entries[i] = entry{dur: durs[base+i], size: spec.SampleSize, flags: flags}
		payload = append(payload, samplePayload(r, spec.SampleSize)...)
	}
	var mw boxWriter
	moofAt := mw.start("moof")
	mw.fullBox("mfhd", 0, 0, u32(seq))
	trafAt := mw.start("traf")
	// tfhd: default-base-is-moof (0x020000), no optional fields.
	mw.fullBox("tfhd", 0, 0x020000, u32(spec.ID))
	mw.fullBox("tfdt", 1, 0, u64(decodeBase))
	trunAt := mw.start("trun")
	// version 0, flags: data-offset(0x1) | duration(0x100) | size(0x200) |
	// sample-flags(0x400).
	mw.buf = append(mw.buf, 0, 0x00, 0x07, 0x01)
	mw.buf = append(mw.buf, u32(uint32(frames))...)
	offsetPos := len(mw.buf)
	mw.buf = append(mw.buf, u32(0)...)
	for _, e := range entries {
		mw.buf = append(mw.buf, u32(e.dur)...)
		mw.buf = append(mw.buf, u32(e.size)...)
		mw.buf = append(mw.buf, u32(e.flags)...)
	}
	mw.end(trunAt)
	mw.end(trafAt)
	mw.end(moofAt)
	// Data offset is relative to the start of the moof and points at the
	// first sample payload, which follows the mdat header.
	putU32(mw.buf[offsetPos:], uint32(len(mw.buf)+8))
	mdat := cat(u32(uint32(len(payload)+8)), []byte("mdat"), payload)
	return append(mw.buf, mdat...)
}

func putU32(b []byte, v uint32) {
	b[0] = byte(v >> 24)
	b[1] = byte(v >> 16)
	b[2] = byte(v >> 8)
	b[3] = byte(v)
}

func mdatOf(payload []byte) []byte {
	return cat(u32(uint32(len(payload)+8)), []byte("mdat"), payload)
}

func concat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func buildFtyp() []byte {
	body := cat([]byte("isom"), u32(0), []byte("isom"), []byte("iso6"))
	return cat(u32(uint32(len(body)+8)), []byte("ftyp"), body)
}

// buildMoov writes moov with one trak per spec. When empty is true the stbl
// tables are written with zero counts, as fragmented files require.
func buildMoov(specs []TrackSpec, tables []stblTables, opts MP4Options, empty bool) []byte {
	var w boxWriter
	moovAt := w.start("moov")
	// mvhd duration is the longest track duration, in the 1ms movie
	// timescale.
	w.fullBox("mvhd", 0, 0, cat(
		u32(0), u32(0), u32(1000),
		u32(movieDurationMS(specs)),
		u32(0x00010000),
		u16(0x0100),
		u16(0), u32(0), u32(0),
		matrix(),
		make([]byte, 24),
		u32(uint32(len(specs)+1)),
	))
	for i, spec := range specs {
		var tbl []stblTables
		if tables != nil && !empty {
			tbl = tables[i : i+1]
		}
		writeTrak(&w, spec, tbl, empty)
	}
	if opts.Fragmented {
		writeMvex(&w, specs)
	}
	w.end(moovAt)
	return w.buf
}

// trackDuration returns a track's total duration in its media timescale,
// using the nominal frame duration; VFR fixtures are close enough for header
// duration and the scanner uses the real per-frame durations regardless.
func trackDuration(spec TrackSpec) uint32 {
	return uint32(spec.Frames) * spec.FrameDur
}

// movieDurationMS returns the longest track duration in milliseconds.
func movieDurationMS(specs []TrackSpec) uint32 {
	var maxMS uint32
	for _, spec := range specs {
		ms := uint64(trackDuration(spec)) * 1000 / uint64(spec.Timescale)
		if uint32(ms) > maxMS {
			maxMS = uint32(ms)
		}
	}
	return maxMS
}

func matrix() []byte {
	vals := []uint32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000}
	var out []byte
	for _, v := range vals {
		out = append(out, u32(v)...)
	}
	return out
}

func writeTrak(w *boxWriter, spec TrackSpec, tbl []stblTables, empty bool) {
	dur := trackDuration(spec)
	trakAt := w.start("trak")
	w.fullBox("tkhd", 0, 0x000007, cat(
		u32(0), u32(0), u32(spec.ID), u32(0),
		u32(dur), u32(0), u32(0), u16(0), u16(0), u16(0), u16(0),
		matrix(), u32(uint32(spec.Width)<<16), u32(uint32(spec.Height)<<16),
	))
	mdiaAt := w.start("mdia")
	w.fullBox("mdhd", 0, 0, cat(
		u32(0), u32(0), u32(spec.Timescale), u32(dur),
		u16(0x55c4), u16(0),
	))
	w.fullBox("hdlr", 0, 0, cat(
		u32(0), spec.handler(), make([]byte, 12), []byte("mediasync\x00"),
	))
	minfAt := w.start("minf")
	if spec.Kind == "video" {
		w.fullBox("vmhd", 0, 1, cat(u16(0), u16(0), u16(0), u16(0)))
	} else {
		w.fullBox("smhd", 0, 0, cat(u16(0), u16(0)))
	}
	dinfAt := w.start("dinf")
	drefAt := w.start("dref")
	w.fullBox("dref", 0, 0, u32(1))
	w.fullBox("url ", 0, 1, nil)
	w.end(drefAt)
	w.end(dinfAt)
	stblAt := w.start("stbl")
	writeStsd(w, spec)
	writeStblTables(w, spec, tbl, empty)
	w.end(stblAt)
	w.end(minfAt)
	w.end(mdiaAt)
	w.end(trakAt)
}

func writeStsd(w *boxWriter, spec TrackSpec) {
	w.fullBox("stsd", 0, 0, u32(1))
	var entry boxWriter
	if spec.Kind == "video" {
		at := entry.start("avc1")
		entry.buf = append(entry.buf, make([]byte, 6)...)
		entry.buf = append(entry.buf, u16(1)...)
		entry.buf = append(entry.buf, make([]byte, 16)...)
		entry.buf = append(entry.buf, u16(spec.Width)...)
		entry.buf = append(entry.buf, u16(spec.Height)...)
		entry.buf = append(entry.buf, u32(0x00480000)...)
		entry.buf = append(entry.buf, u32(0x00480000)...)
		entry.buf = append(entry.buf, u32(0)...)
		entry.buf = append(entry.buf, u16(1)...)
		entry.buf = append(entry.buf, make([]byte, 32)...)
		entry.buf = append(entry.buf, u16(0x0018)...)
		entry.buf = append(entry.buf, u16(0xffff)...)
		entry.end(at)
	} else {
		at := entry.start("mp4a")
		entry.buf = append(entry.buf, make([]byte, 6)...)
		entry.buf = append(entry.buf, u16(1)...)
		entry.buf = append(entry.buf, make([]byte, 8)...)
		entry.buf = append(entry.buf, u16(2)...)
		entry.buf = append(entry.buf, u16(16)...)
		entry.buf = append(entry.buf, u16(0)...)
		entry.buf = append(entry.buf, u16(0)...)
		entry.buf = append(entry.buf, u32(spec.Timescale<<16)...)
		entry.end(at)
	}
	w.buf = append(w.buf, entry.buf...)
}

// writeStblTables writes the sample tables. With empty set, every count is
// zero, which is the fragmented-file shape.
func writeStblTables(w *boxWriter, spec TrackSpec, tbl []stblTables, empty bool) {
	var t stblTables
	has := len(tbl) > 0
	if has {
		t = tbl[0]
	}
	frames := spec.Frames
	sizes := make([]uint32, frames)
	if has {
		sizes = t.sizes
	}
	stts := make([]uint32, 0, 2)
	if has {
		stts = t.stts
	}
	if empty {
		frames, sizes, stts = 0, nil, nil
	}
	// stts
	w.fullBox("stts", 0, 0, cat(u32(uint32(len(stts)/2)), u32s(stts)))
	// ctts (version 0) with one entry when every sample is delayed equally.
	if spec.CompositionDelay > 0 && !empty {
		w.fullBox("ctts", 0, 0, cat(u32(1), u32(uint32(frames)), u32(spec.CompositionDelay)))
	}
	// stsc: one sample per chunk, single entry.
	var stsc []uint32
	if !empty {
		stsc = []uint32{1, 1, 1}
	}
	w.fullBox("stsc", 0, 0, cat(u32(uint32(len(stsc)/3)), u32s(stsc)))
	// stsz with per-sample sizes (sample_size = 0).
	w.fullBox("stsz", 0, 0, cat(u32(0), u32(uint32(frames)), u32s(sizes)))
	// stss when not every frame is a sync sample.
	if spec.KeyEvery > 1 && !empty {
		keys := make([]uint32, 0, frames)
		if has {
			keys = t.keyframes
		}
		w.fullBox("stss", 0, 0, cat(u32(uint32(len(keys))), u32s(keys)))
	}
	// stco with one chunk per sample.
	var offs []uint64
	if has {
		offs = t.offsets
	}
	co := make([]uint32, len(offs))
	for i, o := range offs {
		co[i] = uint32(o)
	}
	w.fullBox("stco", 0, 0, cat(u32(uint32(len(co))), u32s(co)))
}

func u32s(vals []uint32) []byte {
	out := make([]byte, 0, len(vals)*4)
	for _, v := range vals {
		out = append(out, u32(v)...)
	}
	return out
}

func writeMvex(w *boxWriter, specs []TrackSpec) {
	mvexAt := w.start("mvex")
	for _, spec := range specs {
		w.fullBox("trex", 0, 0, cat(
			u32(spec.ID), u32(1), u32(spec.FrameDur), u32(spec.SampleSize), u32(0),
		))
	}
	w.end(mvexAt)
}
