package container

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	mp4 "github.com/abema/go-mp4"
	"github.com/zld/rtx/internal/clock"
)

// Limits bounds resource use before parsing begins.
type Limits struct {
	MaxFileBytes int64
	MaxTracks    int
	MaxSamples   int
}

// DefaultLimits are conservative for a local regression pipeline; they can be
// overridden per call for larger inputs.
func DefaultLimits() Limits {
	return Limits{MaxFileBytes: 512 << 20, MaxTracks: 8, MaxSamples: 2_000_000}
}

func (l Limits) tracks() int {
	if l.MaxTracks <= 0 {
		return DefaultLimits().MaxTracks
	}
	return l.MaxTracks
}

func (l Limits) samples() int {
	if l.MaxSamples <= 0 {
		return DefaultLimits().MaxSamples
	}
	return l.MaxSamples
}

// SampleMap is one decoded sample. Data holds the payload bytes; FileOffset
// points at the payload in the source file.
type SampleMap struct {
	TrackID          uint32 `json:"track_id"`
	Index            int    `json:"index"`
	Size             int64  `json:"size"`
	FileOffset       int64  `json:"file_offset"`
	DurationTicks    int64  `json:"duration_ticks"`
	CompositionTicks int64  `json:"composition_ticks"`
	RawDTSTicks      int64  `json:"raw_dts_ticks"`
	IsSync           bool   `json:"is_sync"`
	Data             []byte `json:"-"`
}

// Track describes one track after parsing.
type Track struct {
	TrackID    uint32      `json:"track_id"`
	Timescale  uint32      `json:"timescale"`
	Handler    string      `json:"handler"`
	IsVideo    bool        `json:"is_video"`
	Fragmented bool        `json:"fragmented"`
	Samples    []SampleMap `json:"samples"`

	// LayoutFingerprint captures the sample-to-file mapping (sizes, offsets,
	// durations, sync flags): any remux that relocates media changes it.
	LayoutFingerprint string `json:"layout_fingerprint"`
	// TimingFingerprint captures the timebase and tick structure only; it is
	// stable across a remux that preserves timing.
	TimingFingerprint string `json:"timing_fingerprint"`
}

// Asset is the full parse result for one file.
type Asset struct {
	Path       string   `json:"path"`
	FileBytes  int64    `json:"file_bytes"`
	MajorBrand string   `json:"major_brand"`
	Tracks     []Track  `json:"tracks"`
	Warnings   []string `json:"warnings,omitempty"`
}

// ReadFile parses path with the given limits.
func ReadFile(path string, limits Limits) (*Asset, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	a, err := Read(f, st.Size(), limits)
	if err != nil {
		return nil, err
	}
	a.Path = path
	return a, nil
}

// Read parses an MP4/MOV stream and extracts every sample body into memory so
// later workers need no container re-read.
func Read(r io.ReadSeeker, fileSize int64, limits Limits) (*Asset, error) {
	if limits.MaxFileBytes > 0 && fileSize > limits.MaxFileBytes {
		return nil, &clock.Error{Kind: clock.ErrLimit, Sample: -1, Offset: fileSize,
			Detail: fmt.Sprintf("file exceeds limit: %d > %d", fileSize, limits.MaxFileBytes)}
	}
	if fileSize <= 0 {
		return nil, &clock.Error{Kind: clock.ErrTruncated, Sample: -1, Offset: 0, Detail: "empty file"}
	}
	p := &parser{r: r, fileSize: uint64(fileSize), limits: limits}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	if err := p.walk(); err != nil {
		return nil, err
	}
	return p.finish()
}

type parser struct {
	r        io.ReadSeeker
	fileSize uint64
	limits   Limits

	majorBrand string
	moofOffset uint64
	tracks     []*trackState
	frags      []*fragment
	warnings   []string
}

type trackState struct {
	id        uint32
	handler   [4]byte
	timescale uint32
	mdhdDur   uint64
	defaults  [4]uint32 // description index, duration, size, flags

	// fragments holds the moof fragments attributed to this track.
	fragments []*fragment

	// Static (non-fragmented) tables.
	entries   []mp4.SttsEntry
	ctts      []mp4.CttsEntry
	sizes     []uint32
	constSize uint32
	chunks    []uint64
	stsc      []mp4.StscEntry
	syncIndex map[uint32]bool
	hasSync   bool
}

type fragment struct {
	moofOffset    uint64
	trackID       uint32
	baseOffset    uint64
	hasBase       bool
	baseDecode    uint64
	hasDecode     bool
	sampleDurDef  uint32
	sampleSizeDef uint32
	sampleFlags   uint32
	hasFlags      bool
	truns         []trunState
}

type trunState struct {
	dataOffset int64
	hasOffset  bool
	firstFlags uint32
	hasFirst   bool
	entries    []mp4.TrunEntry
}

func (p *parser) walk() error {
	_, err := mp4.ReadBoxStructure(p.r, func(h *mp4.ReadHandle) (interface{}, error) {
		switch h.BoxInfo.Type {
		case mp4.BoxTypeFtyp():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			p.majorBrand = string(box.(*mp4.Ftyp).MajorBrand[:])
		case mp4.BoxTypeTrak(), mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(),
			mp4.BoxTypeMvex(), mp4.BoxTypeMoof(), mp4.BoxTypeTraf(), mp4.BoxTypeMoov(),
			mp4.BoxTypeEdts(), mp4.BoxTypeDinf(), mp4.BoxTypeStsd():
			if h.BoxInfo.Type == mp4.BoxTypeTrak() {
				ts := &trackState{syncIndex: map[uint32]bool{}}
				p.tracks = append(p.tracks, ts)
				if len(p.tracks) > p.limits.tracks() {
					return nil, &clock.Error{Kind: clock.ErrLimit, Sample: -1, Offset: int64(h.BoxInfo.Offset),
						Detail: fmt.Sprintf("track count exceeds limit %d", p.limits.tracks())}
				}
			}
			if h.BoxInfo.Type == mp4.BoxTypeTraf() {
				p.frags = append(p.frags, &fragment{moofOffset: p.moofOffset})
			}
			if h.BoxInfo.Type == mp4.BoxTypeMoof() {
				p.moofOffset = h.BoxInfo.Offset
			}
			return h.Expand()
		case mp4.BoxTypeTkhd():
			box, err := p.load(h)
			if err != nil {
				return nil, err
			}
			if t := p.lastTrack(); t != nil {
				t.id = box.(*mp4.Tkhd).TrackID
			}
		case mp4.BoxTypeMdhd():
			box, err := p.load(h)
			if err != nil {
				return nil, err
			}
			mdhd := box.(*mp4.Mdhd)
			if t := p.lastTrack(); t != nil {
				t.timescale = mdhd.Timescale
				t.mdhdDur = mdhd.GetDuration()
			}
		case mp4.BoxTypeHdlr():
			box, err := p.load(h)
			if err != nil {
				return nil, err
			}
			if t := p.lastTrack(); t != nil {
				t.handler = box.(*mp4.Hdlr).HandlerType
			}
		case mp4.BoxTypeStts():
			box, err := p.load(h)
			if err != nil {
				return nil, err
			}
			if t := p.lastTrack(); t != nil {
				t.entries = box.(*mp4.Stts).Entries
			}
		case mp4.BoxTypeCtts():
			box, err := p.load(h)
			if err != nil {
				return nil, err
			}
			if t := p.lastTrack(); t != nil {
				t.ctts = box.(*mp4.Ctts).Entries
			}
		case mp4.BoxTypeStsz():
			box, err := p.load(h)
			if err != nil {
				return nil, err
			}
			stsz := box.(*mp4.Stsz)
			if t := p.lastTrack(); t != nil {
				t.sizes = stsz.EntrySize
				t.constSize = stsz.SampleSize
			}
		case mp4.BoxTypeStsc():
			box, err := p.load(h)
			if err != nil {
				return nil, err
			}
			if t := p.lastTrack(); t != nil {
				t.stsc = box.(*mp4.Stsc).Entries
			}
		case mp4.BoxTypeStco():
			box, err := p.load(h)
			if err != nil {
				return nil, err
			}
			stco := box.(*mp4.Stco)
			if t := p.lastTrack(); t != nil {
				t.chunks = make([]uint64, len(stco.ChunkOffset))
				for i, v := range stco.ChunkOffset {
					t.chunks[i] = uint64(v)
				}
			}
		case mp4.BoxTypeCo64():
			box, err := p.load(h)
			if err != nil {
				return nil, err
			}
			if t := p.lastTrack(); t != nil {
				t.chunks = box.(*mp4.Co64).ChunkOffset
			}
		case mp4.BoxTypeStss():
			box, err := p.load(h)
			if err != nil {
				return nil, err
			}
			if t := p.lastTrack(); t != nil {
				t.hasSync = true
				for _, v := range box.(*mp4.Stss).SampleNumber {
					if v > 0 {
						t.syncIndex[v-1] = true
					}
				}
			}
		case mp4.BoxTypeTrex():
			box, err := p.load(h)
			if err != nil {
				return nil, err
			}
			trex := box.(*mp4.Trex)
			for _, t := range p.tracks {
				if t.id == trex.TrackID {
					t.defaults = [4]uint32{trex.DefaultSampleDescriptionIndex, trex.DefaultSampleDuration,
						trex.DefaultSampleSize, trex.DefaultSampleFlags}
				}
			}
		case mp4.BoxTypeTfhd():
			box, err := p.load(h)
			if err != nil {
				return nil, err
			}
			p.applyTfhd(box.(*mp4.Tfhd))
		case mp4.BoxTypeTfdt():
			box, err := p.load(h)
			if err != nil {
				return nil, err
			}
			tfdt := box.(*mp4.Tfdt)
			if frag := p.currentFrag(); frag != nil {
				if tfdt.GetVersion() == 1 {
					frag.baseDecode = tfdt.BaseMediaDecodeTimeV1
				} else {
					frag.baseDecode = uint64(tfdt.BaseMediaDecodeTimeV0)
				}
				frag.hasDecode = true
			}
		case mp4.BoxTypeTrun():
			box, err := p.load(h)
			if err != nil {
				return nil, err
			}
			if frag := p.currentFrag(); frag != nil {
				trun := box.(*mp4.Trun)
				ts := trunState{entries: trun.Entries}
				if trun.CheckFlag(0x000001) {
					ts.dataOffset = int64(trun.DataOffset)
					ts.hasOffset = true
				}
				if trun.CheckFlag(0x000004) {
					ts.firstFlags = trun.FirstSampleFlags
					ts.hasFirst = true
				}
				frag.truns = append(frag.truns, ts)
			}
		}
		return nil, nil
	})
	if err != nil {
		return classify(err, p.fileSize)
	}
	return nil
}

// The walk closure needs the most recent moof offset; using parser state keeps
// it simple and avoids closure capture ordering surprises.
func (p *parser) load(h *mp4.ReadHandle) (mp4.IBox, error) {
	box, _, err := h.ReadPayload()
	return box, err
}

func (p *parser) lastTrack() *trackState {
	if len(p.tracks) == 0 {
		return nil
	}
	return p.tracks[len(p.tracks)-1]
}

func (p *parser) currentFrag() *fragment {
	if len(p.frags) == 0 {
		return nil
	}
	return p.frags[len(p.frags)-1]
}

func (p *parser) applyTfhd(tfhd *mp4.Tfhd) {
	frag := p.currentFrag()
	if frag == nil {
		return
	}
	frag.trackID = tfhd.TrackID
	if tfhd.CheckFlag(mp4.TfhdBaseDataOffsetPresent) {
		frag.baseOffset = tfhd.BaseDataOffset
		frag.hasBase = true
	}
	if tfhd.CheckFlag(mp4.TfhdDefaultSampleDurationPresent) {
		frag.sampleDurDef = tfhd.DefaultSampleDuration
	}
	if tfhd.CheckFlag(mp4.TfhdDefaultSampleSizePresent) {
		frag.sampleSizeDef = tfhd.DefaultSampleSize
	}
	if tfhd.CheckFlag(mp4.TfhdDefaultSampleFlagsPresent) {
		frag.sampleFlags = tfhd.DefaultSampleFlags
		frag.hasFlags = true
	}
}

// classify maps low-level reader errors onto structured kinds. A short read or
// a box claiming more bytes than remain is a truncation.
func classify(err error, fileSize uint64) error {
	if err == nil {
		return nil
	}
	var ce *clock.Error
	if errors.As(err, &ce) {
		return err
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return &clock.Error{Kind: clock.ErrTruncated, Sample: -1, Offset: int64(fileSize),
			Detail: "unexpected end of container", Err: err}
	}
	return err
}

func (p *parser) finish() (*Asset, error) {
	if len(p.tracks) == 0 {
		return nil, &clock.Error{Kind: clock.ErrTrack, Sample: -1, Offset: 0, Detail: "no tracks found"}
	}
	a := &Asset{FileBytes: int64(p.fileSize), MajorBrand: p.majorBrand, Warnings: p.warnings}
	for i, ts := range p.tracks {
		if ts.timescale == 0 {
			return nil, &clock.Error{Kind: clock.ErrTrack, TrackID: ts.id, Sample: -1, Offset: 0,
				Detail: "track has zero timescale"}
		}
		if ts.id == 0 {
			ts.id = uint32(i + 1)
		}
		ts.fragments = p.fragmentsFor(ts.id)
		tr := Track{TrackID: ts.id, Timescale: ts.timescale, Handler: string(ts.handler[:]),
			IsVideo: ts.handler == [4]byte{'v', 'i', 'd', 'e'}, Fragmented: len(ts.fragments) > 0}
		samples, err := p.mapSamples(ts)
		if err != nil {
			return nil, err
		}
		tr.Samples = samples
		tr.LayoutFingerprint = layoutFingerprint(tr)
		tr.TimingFingerprint = timingFingerprint(tr)
		a.Tracks = append(a.Tracks, tr)
	}
	return a, nil
}

// fragmentsFor selects the moof fragments that belong to track id. A traf
// names its track in tfhd; a fragment without one is attributed to the only
// track, which is unambiguous for single-track media.
func (p *parser) fragmentsFor(id uint32) []*fragment {
	var out []*fragment
	for _, f := range p.frags {
		switch {
		case f.trackID == id:
			out = append(out, f)
		case f.trackID == 0 && len(p.tracks) == 1:
			out = append(out, f)
		}
	}
	return out
}

func (p *parser) mapSamples(ts *trackState) ([]SampleMap, error) {
	var samples []SampleMap
	var err error
	if len(ts.fragments) > 0 {
		samples, err = p.mapFragments(ts)
	} else {
		samples, err = p.mapStatic(ts)
	}
	if err != nil {
		return nil, err
	}
	if len(samples) == 0 {
		return nil, &clock.Error{Kind: clock.ErrEmpty, TrackID: ts.id, Sample: -1, Offset: 0,
			Detail: "track has no samples"}
	}
	if len(samples) > p.limits.samples() {
		return nil, &clock.Error{Kind: clock.ErrLimit, TrackID: ts.id, Sample: p.limits.samples(), Offset: 0,
			Detail: fmt.Sprintf("sample count %d exceeds limit", len(samples))}
	}
	return samples, nil
}

func (p *parser) mapStatic(ts *trackState) ([]SampleMap, error) {
	total := 0
	for _, e := range ts.entries {
		total += int(e.SampleCount)
	}
	if ts.constSize == 0 && total != len(ts.sizes) {
		return nil, &clock.Error{Kind: clock.ErrTruncated, TrackID: ts.id, Sample: -1, Offset: 0,
			Detail: fmt.Sprintf("sample count %d disagrees with stsz entries %d", total, len(ts.sizes))}
	}
	if len(ts.chunks) == 0 {
		return nil, &clock.Error{Kind: clock.ErrTruncated, TrackID: ts.id, Sample: -1, Offset: 0,
			Detail: "no chunk offsets"}
	}
	if total > p.limits.samples() {
		return nil, &clock.Error{Kind: clock.ErrLimit, TrackID: ts.id, Sample: p.limits.samples(), Offset: 0,
			Detail: fmt.Sprintf("sample count %d exceeds limit", total)}
	}

	perChunk := make([]int, len(ts.chunks))
	si := 0
	for ci := range ts.chunks {
		num := 1
		if len(ts.stsc) > 0 {
			for si+1 < len(ts.stsc) && uint32(ci+1) >= ts.stsc[si+1].FirstChunk {
				si++
			}
			num = int(ts.stsc[si].SamplesPerChunk)
		}
		perChunk[ci] = num
	}

	out := make([]SampleMap, 0, total)
	durIdx, durLeft := 0, uint64(0)
	if len(ts.entries) > 0 {
		durLeft = uint64(ts.entries[0].SampleCount)
	}
	ctoIdx, ctoLeft := 0, uint64(0)
	if len(ts.ctts) > 0 {
		ctoLeft = uint64(ts.ctts[0].SampleCount)
	}
	n := 0
	var dts uint64
	for ci, off := range ts.chunks {
		for k := 0; k < perChunk[ci] && n < total; k++ {
			size := ts.constSize
			if size == 0 {
				if n >= len(ts.sizes) {
					return nil, &clock.Error{Kind: clock.ErrTruncated, TrackID: ts.id, Sample: n, Offset: int64(off),
						Detail: "sample size index past end of stsz"}
				}
				size = ts.sizes[n]
			}
			var dur uint32
			for durLeft == 0 && durIdx+1 < len(ts.entries) {
				durIdx++
				durLeft = uint64(ts.entries[durIdx].SampleCount)
			}
			if durIdx < len(ts.entries) {
				dur = ts.entries[durIdx].SampleDelta
				durLeft--
			}
			var cto int64
			for ctoLeft == 0 && ctoIdx+1 < len(ts.ctts) {
				ctoIdx++
				ctoLeft = uint64(ts.ctts[ctoIdx].SampleCount)
			}
			if ctoIdx < len(ts.ctts) {
				ce := ts.ctts[ctoIdx]
				cto = int64(int32(ce.SampleOffsetV0))
				if ce.SampleOffsetV1 != 0 {
					cto = int64(ce.SampleOffsetV1)
				}
				ctoLeft--
			}
			sm := SampleMap{TrackID: ts.id, Index: n, Size: int64(size), FileOffset: int64(off),
				DurationTicks: int64(dur), CompositionTicks: cto, RawDTSTicks: int64(dts), IsSync: true}
			if ts.hasSync {
				sm.IsSync = ts.syncIndex[uint32(n)]
			} else if ts.handler == [4]byte{'v', 'i', 'd', 'e'} && ts.defaults[3] != 0 {
				sm.IsSync = (ts.defaults[3]>>16)&1 == 0
			}
			if err := p.attach(&sm); err != nil {
				return nil, err
			}
			out = append(out, sm)
			dts += uint64(dur)
			off += uint64(size)
			n++
		}
	}
	if n != total {
		return nil, &clock.Error{Kind: clock.ErrTruncated, TrackID: ts.id, Sample: n, Offset: 0,
			Detail: fmt.Sprintf("chunk map produced %d of %d samples", n, total)}
	}
	return out, nil
}

func (p *parser) mapFragments(ts *trackState) ([]SampleMap, error) {
	var out []SampleMap
	for _, frag := range ts.fragments {
		if frag.trackID != 0 && frag.trackID != ts.id {
			// A traf for another track; skip it.
			continue
		}
		base := uint64(frag.moofOffset)
		if frag.hasBase {
			base = frag.baseOffset
		}
		var decode uint64
		if frag.hasDecode {
			decode = frag.baseDecode
		} else if len(out) > 0 {
			prev := out[len(out)-1]
			decode = uint64(prev.RawDTSTicks + prev.DurationTicks)
		}
		cursor := base
		firstRun := true
		for _, run := range frag.truns {
			off := cursor
			if run.hasOffset {
				off = uint64(int64(base) + run.dataOffset)
			} else if firstRun {
				off = base
			}
			firstRun = false
			for i, e := range run.entries {
				dur := e.SampleDuration
				if dur == 0 {
					dur = frag.sampleDurDef
					if dur == 0 {
						dur = ts.defaults[1]
					}
				}
				size := e.SampleSize
				if size == 0 {
					size = frag.sampleSizeDef
					if size == 0 {
						size = ts.defaults[2]
					}
				}
				flags := e.SampleFlags
				if i == 0 && run.hasFirst {
					flags = run.firstFlags
				}
				if flags == 0 {
					flags = frag.sampleFlags
					if flags == 0 {
						flags = ts.defaults[3]
					}
				}
				var cto int64
				if int64(e.SampleCompositionTimeOffsetV0) != 0 {
					cto = int64(e.SampleCompositionTimeOffsetV0)
				}
				if e.SampleCompositionTimeOffsetV1 != 0 {
					cto = int64(e.SampleCompositionTimeOffsetV1)
				}
				sm := SampleMap{TrackID: ts.id, Index: len(out), Size: int64(size), FileOffset: int64(off),
					DurationTicks: int64(dur), CompositionTicks: cto, RawDTSTicks: int64(decode),
					IsSync: (flags>>16)&1 == 0}
				if err := p.attach(&sm); err != nil {
					return nil, err
				}
				out = append(out, sm)
				decode += uint64(dur)
				off += uint64(size)
			}
			cursor = off
		}
	}
	return out, nil
}

func (p *parser) attach(sm *SampleMap) error {
	if sm.Size < 0 {
		return &clock.Error{Kind: clock.ErrTrack, TrackID: sm.TrackID, Sample: sm.Index, Offset: sm.FileOffset,
			Detail: "negative sample size"}
	}
	end := uint64(sm.FileOffset) + uint64(sm.Size)
	if end > p.fileSize {
		return &clock.Error{Kind: clock.ErrTruncated, TrackID: sm.TrackID, Sample: sm.Index,
			Offset: sm.FileOffset, Detail: fmt.Sprintf("sample payload beyond end of file: end=%d file=%d", end, p.fileSize)}
	}
	if sm.Size > p.limits.MaxFileBytes {
		return &clock.Error{Kind: clock.ErrLimit, TrackID: sm.TrackID, Sample: sm.Index, Offset: sm.Size,
			Detail: "sample exceeds size limit"}
	}
	if _, err := p.r.Seek(sm.FileOffset, io.SeekStart); err != nil {
		return err
	}
	data := make([]byte, sm.Size)
	if _, err := io.ReadFull(p.r, data); err != nil {
		return &clock.Error{Kind: clock.ErrTruncated, TrackID: sm.TrackID, Sample: sm.Index,
			Offset: sm.FileOffset, Detail: "short read of sample payload", Err: err}
	}
	sm.Data = data
	return nil
}

func layoutFingerprint(tr Track) string {
	h := sha256.New()
	var b bytes.Buffer
	fmt.Fprintf(&b, "ts=%d;frag=%t;n=%d;", tr.Timescale, tr.Fragmented, len(tr.Samples))
	for _, s := range tr.Samples {
		fmt.Fprintf(&b, "%d:%d:%d:%d:%d:%d;", s.Size, s.FileOffset, s.DurationTicks,
			s.CompositionTicks, s.RawDTSTicks, b2i(s.IsSync))
	}
	h.Write(b.Bytes())
	return hex.EncodeToString(h.Sum(nil))[:32]
}

func timingFingerprint(tr Track) string {
	h := sha256.New()
	fmt.Fprintf(h, "ts=%d;", tr.Timescale)
	for _, s := range tr.Samples {
		fmt.Fprintf(h, "%d/%d/%d;", s.DurationTicks, s.RawDTSTicks, s.CompositionTicks)
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
