// Package fmp4 parses fragmented MP4 segments with github.com/abema/go-mp4.
// It reports per-track sample timing, keyframe positions and the moof/mdat
// extent of each fragment so manifests can be checked against real media.
package fmp4

import (
	"bytes"
	"fmt"
	"io"
	"reflect"
	"sort"

	"github.com/abema/go-mp4"

	"regress/internal"
)

// TrackKind distinguishes video and audio tracks.
type TrackKind string

const (
	KindVideo TrackKind = "video"
	KindAudio TrackKind = "audio"
	KindOther TrackKind = "other"
)

// Sample is one media sample as described by a trun/tfhd and timed from tfdt.
type Sample struct {
	Index      int
	Fragment   int // fragment ordinal the sample belongs to
	Duration   uint32 // ticks in the track timescale
	Size       uint32 // bytes in mdat
	Offset     int64  // absolute byte offset of the sample data
	DecodeTime uint64 // base media decode time in ticks at sample start
	PTS        uint64 // decode time + composition offset (signed, clamped)
	Keyframe   bool
}



// Cue is a keyframe index entry produced from the sample tables.
type Cue struct {
	TrackID      uint32
	Time         uint64 // media ticks at the keyframe's decode time
	SampleIndex  int
	Fragment     int
	MoofOffset   int64
	SampleOffset int64
}

// Fragment is one moof plus the mdat data it addresses.
type Fragment struct {
	Index         int
	MoofOffset    int64
	MoofSize      uint64
	Sequence      uint32
	TrackIDs      []uint32          // tracks with a traf in this moof
	BaseTimes     map[uint32]uint64 // tfdt base decode time per track
	TrackDuration map[uint32]uint64 // summed sample duration per track (ticks)
	SampleCount   int
}

// ColorInfo is the nclx content of a colr box.
type ColorInfo struct {
	Type      string
	Primaries uint16
	Transfer  uint16
	Matrix    uint16
	FullRange bool
}

// Equal reports whether two color descriptions are identical.
func (c *ColorInfo) Equal(o *ColorInfo) bool {
	if c == nil || o == nil {
		return c == o
	}
	return *c == *o
}

// TrackInfo holds static per-track configuration from the init segment.
type TrackInfo struct {
	ID           uint32
	Kind         TrackKind
	Timescale    uint32
	Handler      string
	Codec        string
	Width        uint16
	Height       uint16
	ChannelCount uint16
	SampleRate   uint32 // Hz, from the sample entry
	Color        *ColorInfo
	Encrypted    bool
}

// Segment is a parsed fMP4 segment: init data plus fragments.
type Segment struct {
	Tracks    []TrackInfo
	Fragments []Fragment
	Samples   map[uint32][]Sample
	Cues      []Cue
}

// Track returns the configuration for id.
func (s *Segment) Track(id uint32) (TrackInfo, bool) {
	for _, t := range s.Tracks {
		if t.ID == id {
			return t, true
		}
	}
	return TrackInfo{}, false
}

// Parse reads data as one fragmented MP4 segment (init + media fragments).
func Parse(data []byte) (*Segment, error) {
	r := bytes.NewReader(data)
	p := &parser{r: r, trex: make(map[uint32]trexDefaults), samples: make(map[uint32][]Sample)}
	if err := p.walk(0, uint64(len(data)), scope{}); err != nil {
		return nil, err
	}
	seg := &Segment{
		Tracks:    p.tracks,
		Fragments: p.fragments,
		Samples:   p.samples,
		Cues:      p.cues,
	}
	sort.Slice(seg.Cues, func(i, j int) bool {
		if seg.Cues[i].TrackID != seg.Cues[j].TrackID {
			return seg.Cues[i].TrackID < seg.Cues[j].TrackID
		}
		if seg.Cues[i].Time != seg.Cues[j].Time {
			return seg.Cues[i].Time < seg.Cues[j].Time
		}
		return seg.Cues[i].SampleOffset < seg.Cues[j].SampleOffset
	})
	return seg, nil
}

type trexDefaults struct {
	trackID         uint32
	defaultDuration uint32
	defaultSize     uint32
	defaultFlags    uint32
}

// scope carries the current track and fragment context down the box tree.
type scope struct {
	track   *TrackInfo
	inTrack bool
	traf    *trafState
}

type trafState struct {
	trackID   uint32
	tfhd      *mp4.Tfhd
	tfdt      *mp4.Tfdt
	trun      []*mp4.Trun
	sidx      *mp4.Sidx
}

type parser struct {
	r         *bytes.Reader
	tracks    []TrackInfo
	trex      map[uint32]trexDefaults
	samples   map[uint32][]Sample
	fragments []Fragment
	cues      []Cue
	curFrag   *Fragment
	fragIndex int
}

func (p *parser) wrap(err error, format string, args ...any) error {
	if err == nil {
		return nil
	}
	return core.Wrap(core.CodeFragmentInvalid, core.PhaseFragment, err, format, args...)
}

// walk iterates boxes in [start, end). Container boxes recurse; leaf boxes we
// care about are unmarshalled; everything else is skipped by size.
func (p *parser) walk(start, end uint64, sc scope) error {
	pos := start
	for pos < end {
		if end-pos < 8 {
			return core.NewError(core.CodeFragmentInvalid, core.PhaseFragment,
				"truncated box header at offset %d (%d trailing bytes)", pos, end-pos)
		}
		if _, err := p.r.Seek(int64(pos), io.SeekStart); err != nil {
			return p.wrap(err, "seek to box at %d", pos)
		}
		bi, err := mp4.ReadBoxInfo(p.r)
		if err != nil {
			return p.wrap(err, "read box info at offset %d", pos)
		}
		if bi.Size < bi.HeaderSize || bi.Size > end-pos {
			return core.NewError(core.CodeFragmentInvalid, core.PhaseFragment,
				"box %s at offset %d declares size %d, %d bytes remain",
				bi.Type.String(), pos, bi.Size, end-pos)
		}
		if err := p.box(bi, sc); err != nil {
			return err
		}
		next := pos + bi.Size
		if next <= pos {
			return core.NewError(core.CodeFragmentInvalid, core.PhaseFragment,
				"box %s at offset %d has zero advance", bi.Type.String(), pos)
		}
		pos = next
	}
	if pos != end {
		return core.NewError(core.CodeFragmentInvalid, core.PhaseFragment,
			"box range ended at %d, expected %d", pos, end)
	}
	return nil
}

// payload unmarshals a leaf box into dst. The concrete type is chosen from
// the box's real type, which matters for any-type boxes (sample entries)
// whose Go type reports a placeholder type of its own.
func (p *parser) payload(bi *mp4.BoxInfo, dst mp4.IBox) error {
	if _, err := p.r.Seek(int64(bi.Offset+bi.HeaderSize), io.SeekStart); err != nil {
		return p.wrap(err, "seek to payload of %s", bi.Type.String())
	}
	box, _, err := mp4.UnmarshalAny(p.r, bi.Type, bi.Size-bi.HeaderSize, bi.Context)
	if err != nil {
		return p.wrap(err, "unmarshal %s at offset %d", bi.Type.String(), bi.Offset)
	}
	if err := copyBox(dst, box); err != nil {
		return p.wrap(err, "copy %s at offset %d", bi.Type.String(), bi.Offset)
	}
	return nil
}

// copyBox copies the payload of src into dst, which share a box type.
func copyBox(dst, src mp4.IBox) error {
	dv := reflect.ValueOf(dst).Elem()
	sv := reflect.ValueOf(src).Elem()
	if dv.Type() != sv.Type() {
		return fmt.Errorf("box type mismatch: have %T, want %T", src, dst)
	}
	dv.Set(sv)
	return nil
}

func (p *parser) children(bi *mp4.BoxInfo, sc scope) error {
	return p.walk(bi.Offset+bi.HeaderSize, bi.Offset+bi.Size, sc)
}

func (p *parser) box(bi *mp4.BoxInfo, sc scope) error {
	switch bi.Type {
	case mp4.BoxTypeMoov(), mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(),
		mp4.BoxTypeMvex(), mp4.BoxTypeDinf(), mp4.BoxTypeSinf(), mp4.BoxTypeWave():
		return p.children(bi, sc)
	case mp4.BoxTypeTrak():
		t := &TrackInfo{}
		sc2 := scope{track: t, inTrack: true}
		if err := p.children(bi, sc2); err != nil {
			return err
		}
		if t.ID != 0 {
			p.tracks = append(p.tracks, *t)
		}
		return nil
	case mp4.BoxTypeMoof():
		return p.moof(bi, sc)
	case mp4.BoxTypeTraf():
		return p.traf(bi, sc)
	case mp4.BoxTypeStsd():
		return p.stsd(bi, sc)
	case mp4.BoxTypeTkhd():
		if !sc.inTrack {
			return nil
		}
		var b mp4.Tkhd
		if err := p.payload(bi, &b); err != nil {
			return err
		}
		sc.track.ID = b.TrackID
		return nil
	case mp4.BoxTypeMdhd():
		if !sc.inTrack {
			return nil
		}
		var b mp4.Mdhd
		if err := p.payload(bi, &b); err != nil {
			return err
		}
		sc.track.Timescale = b.Timescale
		return nil
	case mp4.BoxTypeHdlr():
		if !sc.inTrack {
			return nil
		}
		var b mp4.Hdlr
		if err := p.payload(bi, &b); err != nil {
			return err
		}
		sc.track.Handler = string(b.HandlerType[:])
		switch sc.track.Handler {
		case "vide":
			sc.track.Kind = KindVideo
		case "soun":
			sc.track.Kind = KindAudio
		default:
			sc.track.Kind = KindOther
		}
		return nil
	case mp4.BoxTypeTrex():
		var b mp4.Trex
		if err := p.payload(bi, &b); err != nil {
			return err
		}
		p.trex[b.TrackID] = trexDefaults{
			trackID:         b.TrackID,
			defaultDuration: b.DefaultSampleDuration,
			defaultSize:     b.DefaultSampleSize,
			defaultFlags:    b.DefaultSampleFlags,
		}
		return nil
	case mp4.BoxTypeTfhd():
		if sc.traf == nil {
			return p.children(bi, sc)
		}
		var b mp4.Tfhd
		if err := p.payload(bi, &b); err != nil {
			return err
		}
		sc.traf.tfhd = &b
		sc.traf.trackID = b.TrackID
		return nil
	case mp4.BoxTypeTfdt():
		if sc.traf == nil {
			return nil
		}
		var b mp4.Tfdt
		if err := p.payload(bi, &b); err != nil {
			return err
		}
		sc.traf.tfdt = &b
		return nil
	case mp4.BoxTypeTrun():
		if sc.traf == nil {
			return nil
		}
		var b mp4.Trun
		if err := p.payload(bi, &b); err != nil {
			return err
		}
		sc.traf.trun = append(sc.traf.trun, &b)
		return nil
	case mp4.BoxTypeSidx():
		if sc.traf == nil {
			return nil
		}
		var b mp4.Sidx
		if err := p.payload(bi, &b); err != nil {
			return err
		}
		sc.traf.sidx = &b
		return nil
	case mp4.BoxTypeAvc1(), mp4.BoxTypeHvc1():
		return p.entryConfig(bi, sc, KindVideo)
	case mp4.BoxTypeMp4a():
		return p.entryConfig(bi, sc, KindAudio)
	case mp4.BoxTypeEncv():
		if sc.track != nil {
			sc.track.Encrypted = true
		}
		return p.entryConfig(bi, sc, KindVideo)
	case mp4.BoxTypeEnca():
		if sc.track != nil {
			sc.track.Encrypted = true
		}
		return p.entryConfig(bi, sc, KindAudio)
	case mp4.BoxTypeColr():
		return p.colorBox(bi, sc)
	}
	return nil
}

// stsd walks sample entry children, extracting visual/audio configuration.
func (p *parser) stsd(bi *mp4.BoxInfo, sc scope) error {
	if !sc.inTrack {
		return nil
	}
	// stsd: FullBox(4) + entry_count(4), then entries.
	entriesStart := bi.Offset + bi.HeaderSize + 8
	if entriesStart > bi.Offset+bi.Size {
		return core.NewError(core.CodeFragmentInvalid, core.PhaseFragment,
			"stsd at offset %d is too small for its header", bi.Offset)
	}
	return p.walk(entriesStart, bi.Offset+bi.Size, sc)
}

// entryConfig handles a visual or audio sample entry; sample entry children
// carry colr and codec configuration boxes.
func (p *parser) entryConfig(bi *mp4.BoxInfo, sc scope, kind TrackKind) error {
	t := sc.track
	if t == nil {
		return nil
	}
	t.Codec = bi.Type.String()
	var skip uint64
	switch kind {
	case KindVideo:
		var v mp4.VisualSampleEntry
		if err := p.payload(bi, &v); err != nil {
			return err
		}
		t.Width, t.Height = v.Width, v.Height
		skip = 78 // SampleEntry + VisualSampleEntry fixed fields
	case KindAudio:
		var a mp4.AudioSampleEntry
		if err := p.payload(bi, &a); err != nil {
			return err
		}
		t.ChannelCount = a.ChannelCount
		t.SampleRate = a.SampleRate >> 16
		skip = 28
	}
	childStart := bi.Offset + bi.HeaderSize + skip
	if childStart > bi.Offset+bi.Size {
		return nil
	}
	if err := p.walk(childStart, bi.Offset+bi.Size, sc); err != nil {
		return err
	}
	return nil
}

// Handle colr inside sample entry recursion.
func (p *parser) colorBox(bi *mp4.BoxInfo, sc scope) error {
	if sc.track == nil {
		return nil
	}
	var c mp4.Colr
	if err := p.payload(bi, &c); err != nil {
		return err
	}
	sc.track.Color = &ColorInfo{
		Type:      string(c.ColourType[:]),
		Primaries: c.ColourPrimaries,
		Transfer:  c.TransferCharacteristics,
		Matrix:    c.MatrixCoefficients,
		FullRange: c.FullRangeFlag,
	}
	return nil
}

func (p *parser) moof(bi *mp4.BoxInfo, sc scope) error {
	frag := Fragment{
		Index:         p.fragIndex,
		MoofOffset:    int64(bi.Offset),
		MoofSize:      bi.Size,
		BaseTimes:     make(map[uint32]uint64),
		TrackDuration: make(map[uint32]uint64),
	}
	p.curFrag = &frag
	if err := p.children(bi, sc); err != nil {
		return err
	}
	p.fragments = append(p.fragments, frag)
	p.fragIndex++
	p.curFrag = nil
	return nil
}

func (p *parser) traf(bi *mp4.BoxInfo, sc scope) error {
	tr := &trafState{}
	sc2 := sc
	sc2.traf = tr
	if err := p.children(bi, sc2); err != nil {
		return err
	}
	return p.commitTraf(bi, tr)
}

// commitTraf turns one traf into samples using tfhd/tfdt/trun.
func (p *parser) commitTraf(trafBox *mp4.BoxInfo, tr *trafState) error {
	if tr.tfhd == nil {
		return core.NewError(core.CodeFragmentInvalid, core.PhaseFragment,
			"traf at offset %d has no tfhd", trafBox.Offset)
	}
	trackID := tr.trackID
	base := uint64(0)
	if tr.tfdt != nil {
		base = tr.tfdt.GetBaseMediaDecodeTime()
	}
	def := p.trex[trackID]
	defDur := def.defaultDuration
	defSize := def.defaultSize
	defFlags := def.defaultFlags
	if tr.tfhd.GetFlags()&mp4.TfhdDefaultSampleDurationPresent != 0 {
		defDur = tr.tfhd.DefaultSampleDuration
	}
	if tr.tfhd.GetFlags()&mp4.TfhdDefaultSampleSizePresent != 0 {
		defSize = tr.tfhd.DefaultSampleSize
	}
	if tr.tfhd.GetFlags()&mp4.TfhdDefaultSampleFlagsPresent != 0 {
		defFlags = tr.tfhd.DefaultSampleFlags
	}

	// Base data offset resolution. Without an explicit base_data_offset the
	// base is the enclosing moof, and each trun's data_offset is measured
	// from it; default-base-is-moof does not change that for a segment
	// written with explicit trun offsets.
	var dataOffset int64
	if tr.tfhd.GetFlags()&mp4.TfhdBaseDataOffsetPresent != 0 {
		dataOffset = int64(tr.tfhd.BaseDataOffset)
	} else {
		dataOffset = p.moofStart(trafBox)
	}

	samples := p.samples[trackID]
	cur := base
	frag := p.curFrag
	firstEntry := true
	for _, run := range tr.trun {
		runOffset := dataOffset
		if run.GetFlags()&0x000001 != 0 {
			runOffset += int64(run.DataOffset)
		}
		for i := range run.Entries {
			e := run.Entries[i]
			dur := defDur
			if run.GetFlags()&0x000100 != 0 {
				dur = e.SampleDuration
			}
			size := defSize
			if run.GetFlags()&0x000200 != 0 {
				size = e.SampleSize
			}
			flags := defFlags
			explicitFlags := false
			if run.GetFlags()&0x000400 != 0 {
				flags = e.SampleFlags
				explicitFlags = true
			} else if firstEntry && run.GetFlags()&0x000004 != 0 {
				flags = run.FirstSampleFlags
				explicitFlags = true
			}
			firstEntry = false
			keyframe := true
			if explicitFlags {
				// sample_is_non_sync_sample is bit 16.
				keyframe = flags&0x00010000 == 0
			} else if tr.tfhd.GetFlags()&mp4.TfhdDefaultSampleFlagsPresent != 0 {
				keyframe = defFlags&0x00010000 == 0
			}
			cts := int64(0)
			if run.GetFlags()&0x000800 != 0 {
				cts = run.GetSampleCompositionTimeOffset(i)
			}
			pts := int64(cur)
			if cts >= 0 {
				pts += cts
			} else if -cts <= int64(cur) {
				pts += cts
			} else {
				pts = 0
			}
			s := Sample{
				Index:      len(samples),
				Fragment:   frag.Index,
				Duration:   dur,
				Size:       size,
				Offset:     runOffset,
				DecodeTime: cur,
				PTS:        uint64(pts),
				Keyframe:   keyframe,
			}
			samples = append(samples, s)
			if keyframe {
				p.cues = append(p.cues, Cue{
					TrackID:      trackID,
					Time:         cur,
					SampleIndex:  s.Index,
					Fragment:     frag.Index,
					MoofOffset:   frag.MoofOffset,
					SampleOffset: runOffset,
				})
			}
			runOffset += int64(size)
			cur += uint64(dur)
		}
	}
	p.samples[trackID] = samples
	if frag != nil {
		frag.TrackIDs = append(frag.TrackIDs, trackID)
		sort.Slice(frag.TrackIDs, func(i, j int) bool { return frag.TrackIDs[i] < frag.TrackIDs[j] })
		frag.BaseTimes[trackID] = base
		frag.TrackDuration[trackID] = cur - base
		frag.SampleCount += countEntries(tr.trun)
	}
	return nil
}

// moofStart finds the enclosing moof offset from the current fragment.
func (p *parser) moofStart(*mp4.BoxInfo) int64 {
	if p.curFrag != nil {
		return p.curFrag.MoofOffset
	}
	return 0
}

func countEntries(runs []*mp4.Trun) int {
	n := 0
	for _, r := range runs {
		n += len(r.Entries)
	}
	return n
}

// SampleData returns the bytes a sample refers to, bounds-checked.
func (seg *Segment) SampleData(data []byte, s Sample) ([]byte, error) {
	if s.Offset < 0 || s.Size == 0 {
		return nil, nil
	}
	end := s.Offset + int64(s.Size)
	if s.Offset > int64(len(data)) || end > int64(len(data)) {
		return nil, core.NewError(core.CodeSampleOutOfRange, core.PhaseFragment,
			"sample at offset %d size %d exceeds segment length %d", s.Offset, s.Size, len(data))
	}
	return data[s.Offset:end], nil
}
