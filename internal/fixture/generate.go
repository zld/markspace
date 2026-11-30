// Package fixture renders synthetic fragmented MP4 inputs. Every byte is
// produced by this package; no external media files are referenced.
package fixture

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"

	"avcheck/internal/fault"
	"github.com/abema/go-mp4"
)

// Color is a fixture color triple; offset zero means "no colr box".
type Color struct {
	Primaries uint16
	Transfer  uint16
	Matrix    uint16
	FullRange bool
}

// Track is one synthetic track.
type Track struct {
	ID        uint32
	Timescale uint32
	Handler   string
	// Video.
	Width, Height  uint16
	Color          *Color
	SampleDuration uint32
	SampleSize     uint32
	SyncEvery      uint32
	// Audio.
	ChannelCount       uint16
	SampleRate         uint32
	ChnlLayout         uint8
	HasChnl            bool
	SamplesPerFragment uint32
}

// FragmentColor overrides the track's color for a fragment; it is emitted as
// a colr box inside that fragment's traf.
type FragmentColor struct {
	Fragment int
	TrackID  uint32
	Color    Color
}

// Spec describes a fixture file.
type Spec struct {
	Name          string
	Tracks        []Track
	FragmentCount int
	// SequenceOverrides replaces mfhd numbers for a fragment index.
	SequenceOverrides map[int]uint32
	// TfdtOverrides replaces the tfdt tick base for (fragment, track).
	TfdtOverrides map[[2]uint32]uint64
	// FragmentColors adds per-fragment color boxes.
	FragmentColors []FragmentColor
	// CorruptMdat shortens the final mdat payload so its trun overruns it.
	CorruptMdat bool
	// TruncateFragments names fragment indexes whose mdat payload is
	// shortened, so their trun overruns the available bytes. Unlike
	// CorruptMdat it can target a fragment in the middle of the file, which
	// exercises recovery of later fragments across a retained time gap.
	TruncateFragments []int
	// Timescale0 writes an mdhd with timescale 0 on the first audio track,
	// or on the first track when there is no audio.
	Timescale0 bool
}

// Result reports what a fixture contains.
type Result struct {
	Name               string   `json:"name"`
	Path               string   `json:"path"`
	Fragments          int      `json:"fragments"`
	RecoveredFragments int      `json:"recovered_fragments"`
	CorruptFragments   int      `json:"corrupt_fragments"`
	TrackIDs           []uint32 `json:"track_ids"`
	Timescale          uint32   `json:"video_timescale"`
	// VideoFragmentTicks is the decode duration of one fragment's video
	// samples, used to place RTP anchors.
	VideoFragmentTicks uint64 `json:"video_fragment_ticks"`
}

// Report is the generator's aggregate output, written as report.json.
type Report struct {
	Representations []Result `json:"representations"`
	Corrupt         []Result `json:"corrupt"`
}

// GenerateFile writes one fixture and returns its result.
func GenerateFile(dir string, spec Spec) (Result, error) {
	data, res, err := Build(spec)
	if err != nil {
		return Result{}, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return res, fault.Wrap(fault.StageGenerate, fault.ReasonIO, 0, err)
	}
	path := filepath.Join(dir, spec.Name+".mp4")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return res, fault.Wrap(fault.StageGenerate, fault.ReasonIO, 0, err)
	}
	res.Path = path
	return res, nil
}

// Build renders the fixture bytes in memory.
func Build(spec Spec) ([]byte, Result, error) {
	var res Result
	if spec.FragmentCount <= 0 || len(spec.Tracks) == 0 {
		return nil, res, fault.New(fault.StageGenerate, fault.ReasonInvalidArgument, 0,
			"fixture %q needs fragments and tracks", spec.Name)
	}
	var out bytes.Buffer
	writeFtyp(&out)
	writeMoov(&out, spec)

	for i := 0; i < spec.FragmentCount; i++ {
		seq := uint32(i + 1)
		if v, ok := spec.SequenceOverrides[i]; ok {
			seq = v
		}
		writeFragment(&out, spec, i, seq, spec.truncates(i))
	}

	res.Name = spec.Name
	res.Fragments = spec.FragmentCount
	res.CorruptFragments = spec.corruptCount()
	res.RecoveredFragments = spec.FragmentCount - res.CorruptFragments
	for _, t := range spec.Tracks {
		res.TrackIDs = append(res.TrackIDs, t.ID)
		if t.Handler == "vide" && res.Timescale == 0 {
			res.Timescale = t.Timescale
			res.VideoFragmentTicks = uint64(t.SamplesPerFragment) * uint64(t.SampleDuration)
		}
	}
	return out.Bytes(), res, nil
}

// WriteReport writes report.json into dir, sorted for determinism.
func WriteReport(dir string, rep Report) error {
	sort.Slice(rep.Representations, func(i, j int) bool {
		return rep.Representations[i].Name < rep.Representations[j].Name
	})
	sort.Slice(rep.Corrupt, func(i, j int) bool { return rep.Corrupt[i].Name < rep.Corrupt[j].Name })
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return fault.Wrap(fault.StageGenerate, fault.ReasonIO, 0, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fault.Wrap(fault.StageGenerate, fault.ReasonIO, 0, err)
	}
	return os.WriteFile(filepath.Join(dir, "report.json"), append(data, '\n'), 0o644)
}

// truncates reports whether a fragment's mdat payload is shortened.
func (s Spec) truncates(index int) bool {
	if s.CorruptMdat && index == s.FragmentCount-1 {
		return true
	}
	for _, idx := range s.TruncateFragments {
		if idx == index {
			return true
		}
	}
	return false
}

// corruptCount counts distinct corrupted fragment indexes.
func (s Spec) corruptCount() int {
	seen := map[int]bool{}
	if s.CorruptMdat && s.FragmentCount > 0 {
		seen[s.FragmentCount-1] = true
	}
	for _, idx := range s.TruncateFragments {
		if idx >= 0 && idx < s.FragmentCount {
			seen[idx] = true
		}
	}
	return len(seen)
}

func box(typ string, payload []byte) []byte {
	b := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(b[:4], uint32(len(b)))
	copy(b[4:8], typ)
	copy(b[8:], payload)
	return b
}

func fullBox(typ string, version uint8, flags uint32, payload []byte) []byte {
	p := make([]byte, 4+len(payload))
	p[0] = version
	p[1] = byte(flags >> 16)
	p[2] = byte(flags >> 8)
	p[3] = byte(flags)
	copy(p[4:], payload)
	return box(typ, p)
}

func u16(v uint16) []byte { b := make([]byte, 2); binary.BigEndian.PutUint16(b, v); return b }
func u32(v uint32) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, v); return b }
func u64(v uint64) []byte { b := make([]byte, 8); binary.BigEndian.PutUint64(b, v); return b }

func cat(parts ...[]byte) []byte {
	var b bytes.Buffer
	for _, p := range parts {
		b.Write(p)
	}
	return b.Bytes()
}

func writeFtyp(w *bytes.Buffer) {
	w.Write(box("ftyp", cat([]byte("iso6"), u32(0), []byte("iso6"), []byte("cmfc"), []byte("dash"))))
}

func writeMoov(w *bytes.Buffer, spec Spec) {
	zeroIdx := -1
	if spec.Timescale0 {
		for i := range spec.Tracks {
			if spec.Tracks[i].Handler == "soun" {
				zeroIdx = i
				break
			}
		}
		if zeroIdx < 0 {
			zeroIdx = 0
		}
	}
	var traks []byte
	for i := range spec.Tracks {
		traks = append(traks, writeTrak(spec, &spec.Tracks[i], i == zeroIdx)...)
	}
	mvhd := fullBox("mvhd", 0, 0, cat(
		u32(0), u32(0), u32(1000), u32(0), u32(0x00010000),
		u16(0x0100), u16(0), make([]byte, 8),
		make([]byte, 36), make([]byte, 24), u32(uint32(len(spec.Tracks)+1)),
	))
	var trex []byte
	for _, t := range spec.Tracks {
		trex = append(trex, fullBox("trex", 0, 0,
			cat(u32(t.ID), u32(1), u32(t.SampleDuration), u32(t.SampleSize), u32(0)))...)
	}
	w.Write(box("moov", cat(mvhd, traks, box("mvex", trex))))
}

func writeTrak(spec Spec, t *Track, timescale0 bool) []byte {
	tkhd := fullBox("tkhd", 0, 0x000003, cat(
		u32(0), u32(0), u32(t.ID), u32(0), u32(0),
		make([]byte, 8), u16(0), u16(0), u16(0), u16(0),
		make([]byte, 36), u32(0), u32(0),
	))
	ts := t.Timescale
	if timescale0 {
		ts = 0
	}
	mdhd := fullBox("mdhd", 0, 0, cat(u32(0), u32(0), u32(ts), u32(0), u16(0x55c4), u16(0)))
	hdlr := fullBox("hdlr", 0, 0, cat(u32(0), []byte(t.Handler), make([]byte, 12), []byte("avcheck\x00")))
	mediaHeader := fullBox("vmhd", 0, 1, cat(u16(0), u16(0), u16(0), u16(0)))
	if t.Handler == "soun" {
		mediaHeader = fullBox("smhd", 0, 0, cat(u16(0), u16(0)))
	}
	dinf := box("dinf", fullBox("dref", 0, 0, cat(u32(1), fullBox("url ", 0, 1, nil))))
	stsd := fullBox("stsd", 0, 0, cat(u32(1), writeSampleEntry(t)))
	stts := fullBox("stts", 0, 0, cat(u32(1), u32(t.SamplesPerFragment), u32(t.SampleDuration)))
	stsc := fullBox("stsc", 0, 0, cat(u32(1), u32(1), u32(1), u32(1)))
	stsz := fullBox("stsz", 0, 0, cat(u32(t.SampleSize), u32(t.SamplesPerFragment)))
	stco := fullBox("stco", 0, 0, u32(0))
	stss := fullBox("stss", 0, 0, u32(0))
	stbl := box("stbl", cat(stsd, stts, stsc, stsz, stco, stss))
	minf := box("minf", cat(mediaHeader, dinf, stbl))
	mdia := box("mdia", cat(mdhd, hdlr, minf))
	return box("trak", cat(tkhd, mdia))
}

func writeSampleEntry(t *Track) []byte {
	entryBase := cat(make([]byte, 6), u16(1))
	if t.Handler == "soun" {
		payload := cat(entryBase,
			u16(0), u16(0), u32(0),
			u16(t.ChannelCount), u16(16), u16(0), u16(0),
			u32(t.SampleRate<<16),
		)
		var children []byte
		if t.HasChnl {
			children = append(children, fullBox("chnl", 0, 0, []byte{1, t.ChnlLayout})...)
		}
		children = append(children, fullBox("esds", 0, 0,
			[]byte{0x03, 0x19, 0x00, 0x01, 0x00, 0x04, 0x11, 0x40, 0x15, 0x00, 0x00, 0x00,
				0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
				0x00, 0x00, 0x00, 0x00, 0x05, 0x02, 0x12, 0x10})...)
		return box("mp4a", append(payload, children...))
	}
	var children []byte
	if t.Color != nil {
		children = append(children, colorBox(*t.Color)...)
	}
	children = append(children, box("avcC",
		[]byte{1, 0x64, 0x00, 0x1f, 0xff, 0xe1, 0x00, 0x04, 0x67, 0x64, 0x00, 0x1f, 1, 0x00, 0x04, 0x68, 0xee, 0x3c, 0x80})...)
	payload := cat(entryBase,
		u16(0), u16(0), u32(0), u32(0), u32(0),
		u16(t.Width), u16(t.Height),
		u32(0x00480000), u32(0x00480000), u32(0), u16(1),
		make([]byte, 32), u16(0x0018), u16(0xffff),
	)
	return box("avc1", append(payload, children...))
}

func colorBox(c Color) []byte {
	nclx := make([]byte, 11)
	copy(nclx, "nclx")
	binary.BigEndian.PutUint16(nclx[4:], c.Primaries)
	binary.BigEndian.PutUint16(nclx[6:], c.Transfer)
	binary.BigEndian.PutUint16(nclx[8:], c.Matrix)
	if c.FullRange {
		nclx[10] = 0x80
	}
	return box("colr", nclx)
}

func writeFragment(w *bytes.Buffer, spec Spec, fragIndex int, seq uint32, truncateMdat bool) {
	// Data offsets are absolute, so the second pass adds the moof's own
	// start offset to the offset of the mdat payload that follows it. Field
	// widths do not depend on the offset values, so one pass is stable.
	moof := buildMoof(spec, fragIndex, seq, 0)
	target := len(moof) + 8
	moof = buildMoof(spec, fragIndex, seq, target)
	w.Write(moof)

	var payloadLen int
	for _, t := range spec.Tracks {
		payloadLen += int(t.SamplesPerFragment * t.SampleSize)
	}
	if truncateMdat {
		// Declare and emit a payload shorter than the trun needs.
		payloadLen = payloadLen / 2
	}
	data := make([]byte, payloadLen)
	for i := range data {
		data[i] = byte(fragIndex*31 + i)
	}
	w.Write(box("mdat", data))
}

// buildMoof renders one moof. dataBase is the absolute offset of the mdat
// payload that trun data offsets point into.
func buildMoof(spec Spec, fragIndex int, seq uint32, dataBase int) []byte {
	mfhd := mfhdBox(seq)
	var trafs [][]byte
	trackData := 0
	for _, t := range spec.Tracks {
		base := uint64(fragIndex) * uint64(t.SamplesPerFragment) * uint64(t.SampleDuration)
		if v, ok := spec.TfdtOverrides[[2]uint32{uint32(fragIndex), t.ID}]; ok {
			base = v
		}
		tfhd := tfhdBox(t.ID, 0)
		tfdt := tfdtBox(base)
		var extras []byte
		for _, fc := range spec.FragmentColors {
			if fc.Fragment == fragIndex && fc.TrackID == t.ID {
				extras = append(extras, colorBox(fc.Color)...)
			}
		}
		trun := setTrunDataOffset(buildTrun(t), int32(dataBase+trackData))
		trafs = append(trafs, container("traf", tfhd, tfdt, extras, trun))
		trackData += int(t.SamplesPerFragment * t.SampleSize)
	}
	return container("moof", mfhd, join(trafs...))
}

func buildTrun(t Track) []byte {
	samples := t.SamplesPerFragment
	if samples == 0 {
		samples = 1
	}
	entries := make([]mp4.TrunEntry, 0, samples)
	for i := uint32(0); i < samples; i++ {
		flags := uint32(0x01010000)
		if t.Handler == "vide" {
			every := t.SyncEvery
			if every == 0 {
				every = 1
			}
			if i%every == 0 {
				flags = 0x02000000
			}
		}
		entries = append(entries, mp4.TrunEntry{
			SampleDuration: t.SampleDuration,
			SampleSize:     t.SampleSize,
			SampleFlags:    flags,
		})
	}
	return trunBox(entries)
}
