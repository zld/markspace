// Package mp4 parses the sample tables, edit lists and descriptive
// metadata of local MP4/MOV files and builds a random-access index.
//
// Parsing is strict: malformed tables, out-of-range samples and time
// overflow are reported with the track, the byte offset and the phase
// instead of being skipped silently.
package mp4

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/abema/go-mp4"

	"medialab/internal/clock"
)

// Limits bound the work done for one file. They are enforced while parsing
// the sample tables so a hostile or truncated file cannot exhaust memory.
type Limits struct {
	// MaxFileBytes caps the file size (0 = unlimited).
	MaxFileBytes int64
	// MaxSamples caps the total number of samples across tracks.
	MaxSamples int
	// MaxChunks caps the total number of chunks across tracks.
	MaxChunks int
	// MaxTableEntries caps the declared entry count of any single table.
	MaxTableEntries int
}

// DefaultLimits returns conservative defaults for a local media lab.
func DefaultLimits() Limits {
	return Limits{
		MaxFileBytes:    8 << 30,
		MaxSamples:      2_000_000,
		MaxChunks:       4_000_000,
		MaxTableEntries: 4_000_000,
	}
}

// CheckFile rejects files above the configured size.
func (l Limits) CheckFile(size int64) error {
	if l.MaxFileBytes > 0 && size > l.MaxFileBytes {
		return fmt.Errorf("file size %d exceeds limit %d", size, l.MaxFileBytes)
	}
	return nil
}

// CheckEntries rejects a declared table entry count above the limit.
func (l Limits) CheckEntries(kind string, n uint32) error {
	if l.MaxTableEntries > 0 && int64(n) > int64(l.MaxTableEntries) {
		return fmt.Errorf("%s declares %d entries, limit %d", kind, n, l.MaxTableEntries)
	}
	return nil
}

// EditEntry mirrors one elst entry.
type EditEntry struct {
	SegmentDuration int64
	MediaTime       int64
	RateNum         int64
	RateDen         int64
}

// FieldSource records one observed value of a descriptive field and the box
// that supplied it, so conflicting metadata can be explained.
type FieldSource struct {
	Field  string
	Value  string
	Box    string
	Offset int64
}

// ColorInfo holds nclx or profile colour metadata.
type ColorInfo struct {
	Primaries      uint16
	Transfer       uint16
	Matrix         uint16
	FullRange      bool
	ColourType     string
	DescriptorPath string
	Present        bool
}

// Layout describes the sample description used to decode a track.
type Layout struct {
	Kind         string // "video", "audio" or "other"
	Codec        string
	Timescale    uint32
	Width        uint32
	Height       uint32
	ChannelCount uint16
	SampleRate   uint32
	Color        *ColorInfo
	Sources      []FieldSource
	Conflicts    []FieldConflict
}

// Track is one parsed track.
type Track struct {
	ID             uint32
	Handler        [4]byte
	MovieTimescale uint32
	MediaDuration  uint64
	Layout         Layout
	Edits          []EditEntry
	Samples        []Sample
	// TableOffsets keeps the absolute offsets of the sample tables for
	// error reporting.
	TableOffsets TableOffsets
}

// HandlerKind returns a human readable track kind.
func (t *Track) HandlerKind() string {
	switch t.Handler {
	case [4]byte{'v', 'i', 'd', 'e'}:
		return "video"
	case [4]byte{'s', 'o', 'u', 'n'}:
		return "audio"
	}
	return string(t.Handler[:])
}

// Timeline builds the exact program/media mapping for the track.
func (t *Track) Timeline() clock.Timeline {
	edits := make([]clock.EditSegment, 0, len(t.Edits))
	for _, e := range t.Edits {
		rateNum, rateDen := e.RateNum, e.RateDen
		if rateNum == 0 || rateDen == 0 {
			rateNum, rateDen = 1, 1
		}
		edits = append(edits, clock.EditSegment{
			DurationMovieTicks: e.SegmentDuration,
			MediaTimeTicks:     e.MediaTime,
			RateNum:            rateNum,
			RateDen:            rateDen,
		})
	}
	return clock.Timeline{
		TrackID:        t.ID,
		MovieTimescale: int64(t.MovieTimescale),
		TrackTimescale: int64(t.Layout.Timescale),
		Edits:          edits,
	}
}

// File is a fully parsed media file.
type File struct {
	Path           string
	Size           int64
	MajorBrand     string
	MovieTimescale uint32
	MovieDuration  uint64
	Tracks         []*Track
}

// Confine resolves path against root and rejects escapes. The root and the
// target are both made absolute and symlink-free before comparison.
func Confine(root, path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("empty path")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	target := path
	if !filepath.IsAbs(target) {
		target = filepath.Join(absRoot, target)
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	resolvedRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", fmt.Errorf("resolve root %s: %w", absRoot, err)
	}
	resolvedTarget, err := filepath.EvalSymlinks(absTarget)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", absTarget, err)
	}
	rel, err := filepath.Rel(resolvedRoot, resolvedTarget)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("path %s escapes root %s", path, root)
	}
	return resolvedTarget, nil
}

// Open parses the file at path, enforcing limits and confinement to root.
func Open(root, path string, limits Limits) (*File, error) {
	resolved, err := Confine(root, path)
	if err != nil {
		return nil, clock.Wrap(0, 0, clock.StageParse, "open", err)
	}
	f, err := os.Open(resolved)
	if err != nil {
		return nil, clock.Wrap(0, 0, clock.StageParse, "open", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, clock.Wrap(0, 0, clock.StageParse, "stat", err)
	}
	if info.IsDir() {
		return nil, clock.Wrap(0, 0, clock.StageParse, "open",
			fmt.Errorf("%s is a directory", resolved))
	}
	if err := limits.CheckFile(info.Size()); err != nil {
		return nil, clock.Wrap(0, 0, clock.StageParse, "limits", err)
	}
	file, err := Parse(f, info.Size(), limits)
	if err != nil {
		return nil, err
	}
	file.Path = resolved
	file.Size = info.Size()
	return file, nil
}

// Parse reads a seekable media file and returns its tracks. fileSize is
// used to reject samples whose byte range falls outside the file (0 means
// unknown).
func Parse(r io.ReadSeeker, fileSize int64, limits Limits) (*File, error) {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, clock.Wrap(0, 0, clock.StageParse, "seek", err)
	}
	f := &File{Size: fileSize}

	if err := parseFtyp(r, f); err != nil {
		return nil, err
	}
	if err := parseMvhd(r, f); err != nil {
		return nil, err
	}

	trakBoxes, err := mp4.ExtractBox(r, nil, mp4.BoxPath{mp4.BoxTypeMoov(), mp4.BoxTypeTrak()})
	if err != nil {
		return nil, clock.Wrap(0, 0, clock.StageParse, "trak", err)
	}
	totalSamples, totalChunks := 0, 0
	for _, bi := range trakBoxes {
		track, chunks, err := parseTrak(r, bi, f.MovieTimescale, fileSize, limits)
		if err != nil {
			return nil, err
		}
		totalSamples += len(track.Samples)
		totalChunks += chunks
		if limits.MaxSamples > 0 && totalSamples > limits.MaxSamples {
			return nil, clock.Wrap(track.ID, int64(bi.Offset), clock.StageParse, "limits",
				fmt.Errorf("total samples %d exceed limit %d", totalSamples, limits.MaxSamples))
		}
		if limits.MaxChunks > 0 && totalChunks > limits.MaxChunks {
			return nil, clock.Wrap(track.ID, int64(bi.Offset), clock.StageParse, "limits",
				fmt.Errorf("total chunks %d exceed limit %d", totalChunks, limits.MaxChunks))
		}
		f.Tracks = append(f.Tracks, track)
	}
	if len(f.Tracks) == 0 {
		return nil, clock.Wrap(0, 0, clock.StageParse, "trak", errors.New("no tracks found"))
	}
	return f, nil
}

func parseFtyp(r io.ReadSeeker, f *File) error {
	boxes, err := mp4.ExtractBox(r, nil, mp4.BoxPath{mp4.BoxTypeFtyp()})
	if err != nil {
		return clock.Wrap(0, 0, clock.StageParse, "ftyp", err)
	}
	if len(boxes) == 0 {
		return nil
	}
	bi := boxes[0]
	if _, err := bi.SeekToPayload(r); err != nil {
		return clock.Wrap(0, int64(bi.Offset), clock.StageParse, "ftyp", err)
	}
	var ftyp mp4.Ftyp
	if _, err := mp4.Unmarshal(r, bi.Size-bi.HeaderSize, &ftyp, bi.Context); err != nil {
		return clock.Wrap(0, int64(bi.Offset), clock.StageParse, "ftyp", err)
	}
	f.MajorBrand = string(ftyp.MajorBrand[:])
	return nil
}

func parseMvhd(r io.ReadSeeker, f *File) error {
	boxes, err := mp4.ExtractBoxWithPayload(r, nil, mp4.BoxPath{mp4.BoxTypeMoov(), mp4.BoxTypeMvhd()})
	if err != nil {
		return clock.Wrap(0, 0, clock.StageParse, "mvhd", err)
	}
	if len(boxes) == 0 {
		return clock.Wrap(0, 0, clock.StageParse, "mvhd", errors.New("moov/mvhd box not found"))
	}
	mvhd := boxes[0].Payload.(*mp4.Mvhd)
	if mvhd.Timescale == 0 {
		return clock.Wrap(0, int64(boxes[0].Info.Offset), clock.StageParse, "mvhd",
			errors.New("movie timescale is zero"))
	}
	f.MovieTimescale = mvhd.Timescale
	f.MovieDuration = mvhd.GetDuration()
	return nil
}

// boxPayload is one decoded box with its location.
type boxPayload struct {
	Info    mp4.BoxInfo
	Payload mp4.IBox
}

// extractPayloads locates each path and decodes its payloads separately so a
// malformed table is reported against its own box offset and track, not
// against the enclosing trak.
func extractPayloads(r io.ReadSeeker, parent *mp4.BoxInfo, trackID uint32, paths []mp4.BoxPath, parentOffset int64) ([]boxPayload, error) {
	var out []boxPayload
	for _, path := range paths {
		infos, err := mp4.ExtractBox(r, parent, path)
		if err != nil {
			op := path[len(path)-1].String()
			return nil, clock.Wrap(trackID, parentOffset, clock.StageParse, op, err)
		}
		for _, bi := range infos {
			if _, err := bi.SeekToPayload(r); err != nil {
				return nil, clock.Wrap(trackID, int64(bi.Offset), clock.StageParse, bi.Type.String(), err)
			}
			payload, _, err := mp4.UnmarshalAny(r, bi.Type, bi.Size-bi.HeaderSize, bi.Context)
			if err != nil {
				return nil, clock.Wrap(trackID, int64(bi.Offset), clock.StageParse, bi.Type.String(),
					fmt.Errorf("malformed %s box: %w", bi.Type.String(), err))
			}
			out = append(out, boxPayload{Info: *bi, Payload: payload})
		}
	}
	return out, nil
}

func parseTrak(r io.ReadSeeker, trak *mp4.BoxInfo, movieTimescale uint32, fileSize int64, limits Limits) (*Track, int, error) {
	payloads, err := extractPayloads(r, trak, 0, []mp4.BoxPath{
		{mp4.BoxTypeTkhd()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMdhd()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeHdlr()},
		{mp4.BoxTypeEdts(), mp4.BoxTypeElst()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeStsd()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeStsd(), mp4.BoxTypeAny()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeStsd(), mp4.BoxTypeAny(), mp4.BoxTypeColr()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeStts()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeCtts()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeStsc()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeStsz()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeStco()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeCo64()},
		{mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeStss()},
	}, int64(trak.Offset))
	if err != nil {
		var e *clock.Error
		if errors.As(err, &e) && e.TrackID == 0 {
			// Adopt the track id from tkhd when it is already known: the
			// caller cannot know it from a partial parse, so re-derive it.
			if id, idErr := trackIDOf(r, trak); idErr == nil && id != 0 {
				e.TrackID = id
			}
		}
		return nil, 0, err
	}

	track := &Track{MovieTimescale: movieTimescale}
	var (
		mdhd    *mp4.Mdhd
		elst    *mp4.Elst
		stts    *mp4.Stts
		ctts    *mp4.Ctts
		stsc    *mp4.Stsc
		stsz    *mp4.Stsz
		stco    *mp4.Stco
		co64    *mp4.Co64
		stss    *mp4.Stss
		stsd    *mp4.Stsd
		entries []boxPayload
		offsets TableOffsets
	)
	for _, bp := range payloads {
		boxOffset := int64(bp.Info.Offset)
		switch p := bp.Payload.(type) {
		case *mp4.Tkhd:
			track.ID = p.TrackID
		case *mp4.Mdhd:
			mdhd = p
			track.Layout.Timescale = p.Timescale
			track.MediaDuration = p.GetDuration()
		case *mp4.Hdlr:
			track.Handler = p.HandlerType
		case *mp4.Elst:
			elst = p
		case *mp4.Stsd:
			stsd = p
		case *mp4.Stts:
			stts, offsets.Stts = p, boxOffset
		case *mp4.Ctts:
			ctts, offsets.Ctts = p, boxOffset
		case *mp4.Stsc:
			stsc, offsets.Stsc = p, boxOffset
		case *mp4.Stsz:
			stsz, offsets.Stsz = p, boxOffset
		case *mp4.Stco:
			stco, offsets.Stco = p, boxOffset
		case *mp4.Co64:
			co64, offsets.Stco = p, boxOffset
		case *mp4.Stss:
			stss, offsets.Stss = p, boxOffset
		default:
			entries = append(entries, bp)
		}
	}
	track.TableOffsets = offsets
	offset := int64(trak.Offset)

	if track.ID == 0 {
		return nil, 0, clock.Wrap(0, offset, clock.StageParse, "tkhd", errors.New("track id is zero"))
	}
	if mdhd == nil {
		return nil, 0, clock.Wrap(track.ID, offset, clock.StageParse, "mdhd", errors.New("mdhd box not found"))
	}
	if mdhd.Timescale == 0 {
		return nil, 0, clock.Wrap(track.ID, offset, clock.StageParse, "mdhd", errors.New("track timescale is zero"))
	}
	if stts == nil {
		return nil, 0, clock.Wrap(track.ID, offset, clock.StageParse, "stts", errors.New("stts box not found"))
	}
	if stsc == nil {
		return nil, 0, clock.Wrap(track.ID, offset, clock.StageParse, "stsc", errors.New("stsc box not found"))
	}
	if stsz == nil {
		return nil, 0, clock.Wrap(track.ID, offset, clock.StageParse, "stsz", errors.New("stsz box not found"))
	}
	if stco == nil && co64 == nil {
		return nil, 0, clock.Wrap(track.ID, offset, clock.StageParse, "stco", errors.New("stco/co64 box not found"))
	}
	if elst != nil {
		if err := limits.CheckEntries("elst", elst.EntryCount); err != nil {
			return nil, 0, clock.Wrap(track.ID, offset, clock.StageParse, "elst", err)
		}
		for i := range elst.Entries {
			duration := elst.GetSegmentDuration(i)
			if duration > uint64(1<<63-1) {
				return nil, 0, clock.Wrap(track.ID, offset, clock.StageParse, "elst",
					fmt.Errorf("edit %d duration %d overflows int64", i, duration))
			}
			track.Edits = append(track.Edits, EditEntry{
				SegmentDuration: int64(duration),
				MediaTime:       elst.GetMediaTime(i),
				RateNum:         int64(elst.Entries[i].MediaRateInteger),
				RateDen:         1,
			})
		}
	}

	if err := parseLayout(entries, track, stsd); err != nil {
		return nil, 0, err
	}

	in := TableInput{
		TrackID:      track.ID,
		Sizes:        SampleSizeTable{SampleCount: stsz.SampleCount, FixedSize: stsz.SampleSize, Sizes: stsz.EntrySize},
		ChunkOffsets: chunkOffsets(stco, co64),
		Limits:       limits,
		FileSize:     fileSize,
		Offsets:      offsets,
	}
	for _, e := range stts.Entries {
		in.Times = append(in.Times, TimeEntry{SampleCount: e.SampleCount, SampleDelta: e.SampleDelta})
	}
	if ctts != nil {
		for i := range ctts.Entries {
			in.Compositions = append(in.Compositions, CompositionEntry{
				SampleCount:       ctts.Entries[i].SampleCount,
				CompositionOffset: ctts.GetSampleOffset(i),
			})
		}
	}
	for _, e := range stsc.Entries {
		in.ChunkMap = append(in.ChunkMap, ChunkSampleEntry{
			FirstChunk:             e.FirstChunk,
			SamplesPerChunk:        e.SamplesPerChunk,
			SampleDescriptionIndex: e.SampleDescriptionIndex,
		})
	}
	if stss != nil {
		in.SyncSamples = stss.SampleNumber
		in.HasStss = true
	}
	if stsd != nil {
		in.SampleDescriptionCount = stsd.EntryCount
	}
	samples, chunks, err := BuildSamples(in)
	if err != nil {
		return nil, 0, err
	}
	track.Samples = samples
	return track, chunks, nil
}

// trackIDOf reads just the tkhd track id, used to attribute early table
// failures to the right track.
func trackIDOf(r io.ReadSeeker, trak *mp4.BoxInfo) (uint32, error) {
	boxes, err := mp4.ExtractBox(r, trak, mp4.BoxPath{mp4.BoxTypeTkhd()})
	if err != nil || len(boxes) == 0 {
		return 0, err
	}
	bi := boxes[0]
	if _, err := bi.SeekToPayload(r); err != nil {
		return 0, err
	}
	var tkhd mp4.Tkhd
	if _, err := mp4.Unmarshal(r, bi.Size-bi.HeaderSize, &tkhd, bi.Context); err != nil {
		return 0, err
	}
	return tkhd.TrackID, nil
}

func chunkOffsets(stco *mp4.Stco, co64 *mp4.Co64) []uint64 {
	if stco != nil {
		out := make([]uint64, len(stco.ChunkOffset))
		for i, v := range stco.ChunkOffset {
			out[i] = uint64(v)
		}
		return out
	}
	if co64 != nil {
		return co64.ChunkOffset
	}
	return nil
}
