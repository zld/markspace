// Package mp4 indexes local MP4 containers with go-mp4. It validates the box
// tree, derives essence/container/metadata digests, and reports truncation
// with stable error codes and byte offsets so recovery can be audited.
package mp4

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"os"
	"sort"

	mp4lib "github.com/abema/go-mp4"

	"archivectl/internal/asset"
	"archivectl/internal/clock"
)

// Issue is one structural or semantic problem found while indexing.
type Issue struct {
	Code   string `json:"code"`
	Offset int64  `json:"offset"`
	Detail string `json:"detail"`
}

func (i Issue) String() string {
	return fmt.Sprintf("%s offset=%d: %s", i.Code, i.Offset, i.Detail)
}

// BoxRef identifies a box in the container tree.
type BoxRef struct {
	Type   string `json:"type"`
	Offset int64  `json:"offset"`
	Size   int64  `json:"size"`
	Depth  int    `json:"depth"`
	Path   string `json:"path"`
}

// Range is a half-open byte range inside the file.
type Range struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

// EditEntry is one edit-list entry, expressed on the media timescale.
type EditEntry struct {
	MediaTime       int64  `json:"media_time"`
	SegmentDuration uint64 `json:"segment_duration"`
}

// Segment is one fragmented-MP4 movie fragment.
type Segment struct {
	TrackID             uint32 `json:"track_id"`
	MoofOffset          uint64 `json:"moof_offset"`
	BaseMediaDecodeTime uint64 `json:"base_media_decode_time"`
	SampleCount         uint32 `json:"sample_count"`
	Duration            uint32 `json:"duration"`
}

// Track describes one indexed track.
type Track struct {
	TrackID          uint32      `json:"track_id"`
	Handler          string      `json:"handler"`
	Codec            string      `json:"codec"`
	Timescale        uint32      `json:"timescale"`
	Duration         uint64      `json:"duration"`
	DurationNs       int64       `json:"duration_ns"`
	SampleCount      int         `json:"sample_count"`
	ChunkCount       int         `json:"chunk_count"`
	TotalSampleBytes uint64      `json:"total_sample_bytes"`
	FirstSampleAt    uint64      `json:"first_sample_offset"`
	LastSampleEnd    uint64      `json:"last_sample_end"`
	EditList         []EditEntry `json:"edit_list,omitempty"`
	Segments         []Segment   `json:"segments,omitempty"`
}

// BitrateBps returns the track bitrate from sample bytes and duration.
func (t Track) BitrateBps() float64 {
	if t.DurationNs <= 0 {
		return 0
	}
	return float64(t.TotalSampleBytes) * 8 * float64(clock.Second) / float64(t.DurationNs)
}

// Index is the parsed container view plus digests.
type Index struct {
	Path            string   `json:"path"`
	Size            int64    `json:"size"`
	FastStart       bool     `json:"fast_start"`
	Fragmented      bool     `json:"fragmented"`
	HasMoov         bool     `json:"has_moov"`
	HasMdat         bool     `json:"has_mdat"`
	Timescale       uint32   `json:"timescale"`
	Duration        uint64   `json:"duration"`
	DurationNs      int64    `json:"duration_ns"`
	Tracks          []Track  `json:"tracks"`
	TopLevel        []BoxRef `json:"top_level"`
	Boxes           int      `json:"box_count"`
	MDAT            []Range  `json:"mdat"`
	ContentDigest   string   `json:"content_sha256"`
	ContainerDigest string   `json:"container_sha256"`
	MetadataDigest  string   `json:"metadata_sha256"`
	Issues          []Issue  `json:"issues,omitempty"`
	Truncated       bool     `json:"truncated"`

	// metaRanges and topSeq are internal digest inputs.
	metaRanges []Range
	topSeq     []string
}

// Options bounds resource use for hostile inputs.
type Options struct {
	MaxBytes int64 // refuse files larger than this; 0 means 8 GiB
	MaxDepth int   // box nesting guard; 0 means 16
}

func (o Options) maxBytes() int64 {
	if o.MaxBytes > 0 {
		return o.MaxBytes
	}
	return 8 << 30
}

func (o Options) maxDepth() int {
	if o.MaxDepth > 0 {
		return o.MaxDepth
	}
	return 16
}

// containerTypes are boxes whose payload is a sequence of child boxes. Free
// and skip boxes are padding and are deliberately not descended into.
var containerTypes = map[string]bool{
	"moov": true, "trak": true, "mdia": true, "minf": true, "stbl": true,
	"edts": true, "dinf": true, "moof": true, "traf": true, "mvex": true,
	"udta": true, "ilst": true, "meta": true,
}

// metadataRoots are boxes excluded from the container layout signature and
// hashed as metadata, so a metadata-only edit does not force a reindex.
// Padding boxes (free/skip) are excluded from both signatures: padding is not
// content and must not perturb a digest.
var metadataRoots = map[string]bool{"udta": true, "meta": true, "ilst": true}

// paddingTypes are layout-neutral padding boxes.
var paddingTypes = map[string]bool{"free": true, "skip": true}

type trackBuilder struct {
	trackID uint32
	handler string
	codec   string
	inTrak  bool
}

// IndexFile parses path and returns its index. A file that is structurally
// truncated returns an index with Truncated=true and at least one issue; the
// error is non-nil only for I/O problems.
func IndexFile(path string, opts Options) (*Index, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, clock.Wrap(clock.CodeInput, err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, clock.Wrap(clock.CodeInput, err)
	}
	return IndexReader(f, st.Size(), path, opts)
}

// ReadSeekerAt is the minimum reader capability required for indexing.
type ReadSeekerAt interface {
	io.ReadSeeker
	io.ReaderAt
}

// IndexReader indexes an MP4 from an already-open seekable reader.
func IndexReader(r ReadSeekerAt, size int64, path string, opts Options) (*Index, error) {
	idx := &Index{Path: path, Size: size}
	if size > opts.maxBytes() {
		idx.addIssue(clock.CodeInput, 0, fmt.Sprintf("file size %d exceeds limit %d", size, opts.maxBytes()))
		idx.Truncated = true
		return idx, nil
	}
	var builders []*trackBuilder
	w := &walker{idx: idx, r: r, size: uint64(size), maxDepth: opts.maxDepth(), tracks: &builders}
	if err := w.walkRange(0, uint64(size), 0, "", true); err != nil {
		idx.addIssue(clock.CodeMP4Structure, 0, err.Error())
		idx.Truncated = true
	}
	w.finishMetaRanges()
	if len(builders) > 0 {
		idx.Fragmented = idx.Fragmented || w.sawMoof
	}

	// Sample tables and codec details come from go-mp4 once the structure
	// is known to be intact.
	if !idx.Truncated && idx.HasMoov {
		probe, perr := mp4lib.Probe(io.NewSectionReader(r, 0, size))
		if perr != nil {
			idx.addIssue(clock.CodeMP4Structure, 0, "probe failed: "+perr.Error())
			idx.Truncated = true
		} else {
			idx.applyProbe(probe, builders)
		}
	}
	if !idx.Truncated {
		if err := idx.computeDigests(r); err != nil {
			return nil, clock.Wrap(clock.CodeInput, err)
		}
	}
	idx.FinishRanges()
	return idx, nil
}

func (idx *Index) addIssue(code string, offset int64, detail string) {
	idx.Issues = append(idx.Issues, Issue{Code: code, Offset: offset, Detail: detail})
}

// walker implements the structural traversal.
type walker struct {
	idx      *Index
	r        ReadSeekerAt
	size     uint64
	maxDepth int
	tracks   *[]*trackBuilder
	sawMoof  bool
	meta     []Range
	// topSeq is the ordered sequence of top-level box types used for the
	// container layout signature.
	topSeq []string
}

func (w *walker) walkRange(start, end uint64, depth int, prefix string, top bool) error {
	if depth > w.maxDepth {
		w.idx.addIssue(clock.CodeMP4Structure, int64(start), "box nesting exceeds limit")
		w.idx.Truncated = true
		return nil
	}
	off := start
	for off < end {
		remaining := end - off
		if remaining < 8 {
			w.idx.addIssue(clock.CodeTruncated, int64(off), fmt.Sprintf("%d trailing bytes cannot form a box header", remaining))
			w.idx.Truncated = true
			return nil
		}
		var hdr [16]byte
		if _, err := w.r.Seek(int64(off), io.SeekStart); err != nil {
			return err
		}
		if _, err := io.ReadFull(w.r, hdr[:8]); err != nil {
			w.idx.addIssue(clock.CodeTruncated, int64(off), "short box header")
			w.idx.Truncated = true
			return nil
		}
		boxSize := uint64(binary.BigEndian.Uint32(hdr[0:4]))
		boxType := string(hdr[4:8])
		headerSize := uint64(8)
		switch boxSize {
		case 0:
			boxSize = end - off
		case 1:
			if remaining < 16 {
				w.idx.addIssue(clock.CodeTruncated, int64(off), "truncated 64-bit box size")
				w.idx.Truncated = true
				return nil
			}
			if _, err := io.ReadFull(w.r, hdr[8:16]); err != nil {
				w.idx.addIssue(clock.CodeTruncated, int64(off), "short 64-bit box header")
				w.idx.Truncated = true
				return nil
			}
			boxSize = binary.BigEndian.Uint64(hdr[8:16])
			headerSize = 16
		}
		if boxSize < headerSize {
			w.idx.addIssue(clock.CodeMP4Box, int64(off), fmt.Sprintf("box %q declares size %d below header size %d", boxType, boxSize, headerSize))
			w.idx.Truncated = true
			return nil
		}
		if boxSize > remaining {
			w.idx.addIssue(clock.CodeMP4Structure, int64(off),
				fmt.Sprintf("box %q declares size %d but only %d bytes remain", boxType, boxSize, remaining))
			w.idx.Truncated = true
			// Record the declared box for diagnostics, then stop.
			w.record(boxType, off, boxSize, depth, prefix, top)
			return nil
		}
		w.record(boxType, off, boxSize, depth, prefix, top)
		payloadStart := off + headerSize
		payloadEnd := off + boxSize

		switch boxType {
		case "mdat":
			w.idx.HasMdat = true
			w.idx.MDAT = append(w.idx.MDAT, Range{Start: int64(payloadStart), End: int64(payloadEnd)})
		case "moov":
			w.idx.HasMoov = true
		case "moof":
			w.sawMoof = true
		case "trak":
			*w.tracks = append(*w.tracks, &trackBuilder{})
		case "hdlr":
			w.readHandler(payloadStart, payloadEnd, prefix)
		case "stsd":
			w.readStsd(payloadStart, payloadEnd, prefix)
		}
		// Metadata digests include the top-level metadata roots and any udta
		// nested inside moov/trak. A metadata-only edit leaves essence and
		// layout untouched but changes this digest.
		if metadataRoots[boxType] && (depth <= 1 || boxType == "udta") {
			w.meta = append(w.meta, Range{Start: int64(off), End: int64(off + boxSize)})
		}
		if containerTypes[boxType] {
			childStart := payloadStart
			if boxType == "meta" {
				childStart += 4 // version/flags
			}
			if childStart < payloadEnd {
				if err := w.walkRange(childStart, payloadEnd, depth+1, prefix+"/"+boxType, false); err != nil {
					return err
				}
			}
		}
		off += boxSize
	}
	return nil
}

func (w *walker) record(boxType string, off, size uint64, depth int, prefix string, top bool) BoxRef {
	ref := BoxRef{Type: boxType, Offset: int64(off), Size: int64(size), Depth: depth, Path: prefix + "/" + boxType}
	if top {
		w.idx.TopLevel = append(w.idx.TopLevel, ref)
		w.topSeq = append(w.topSeq, boxType)
	}
	w.idx.Boxes++
	return ref
}

func (w *walker) readHandler(payloadStart, payloadEnd uint64, prefix string) {
	if len(*w.tracks) == 0 || payloadEnd-payloadStart < 12 {
		return
	}
	var buf [12]byte
	if _, err := w.r.Seek(int64(payloadStart), io.SeekStart); err != nil {
		return
	}
	if _, err := io.ReadFull(w.r, buf[:]); err != nil {
		return
	}
	(*w.tracks)[len(*w.tracks)-1].handler = sanitizeFourCC(string(buf[8:12]))
}

func (w *walker) readStsd(payloadStart, payloadEnd uint64, prefix string) {
	if len(*w.tracks) == 0 || payloadEnd-payloadStart < 16 {
		return
	}
	// stsd: fullbox(4) entry_count(4) then sample entries. Each entry has
	// an 8-byte box header; the type identifies the codec.
	var buf [16]byte
	if _, err := w.r.Seek(int64(payloadStart), io.SeekStart); err != nil {
		return
	}
	if _, err := io.ReadFull(w.r, buf[:]); err != nil {
		return
	}
	(*w.tracks)[len(*w.tracks)-1].codec = sanitizeFourCC(string(buf[12:16]))
}

func sanitizeFourCC(s string) string {
	out := make([]rune, 0, 4)
	for _, r := range s {
		if r >= 0x20 && r < 0x7f {
			out = append(out, r)
		} else {
			out = append(out, '.')
		}
	}
	return string(out)
}

func (w *walker) finishMetaRanges() {
	sort.Slice(w.meta, func(i, j int) bool { return w.meta[i].Start < w.meta[j].Start })
	w.idx.metaRanges = w.meta
	w.idx.topSeq = w.topSeq
}

// FinishRanges sorts ranges deterministically.
func (idx *Index) FinishRanges() {
	sort.Slice(idx.MDAT, func(i, j int) bool { return idx.MDAT[i].Start < idx.MDAT[j].Start })
	sort.Slice(idx.TopLevel, func(i, j int) bool { return idx.TopLevel[i].Offset < idx.TopLevel[j].Offset })
}

func (idx *Index) applyProbe(p *mp4lib.ProbeInfo, builders []*trackBuilder) {
	idx.Timescale = p.Timescale
	idx.Duration = p.Duration
	if p.Timescale > 0 {
		idx.DurationNs = scaleToNs(p.Duration, p.Timescale)
	}
	fastStart := true
	seenMdat := false
	for _, b := range idx.TopLevel {
		if b.Type == "mdat" {
			seenMdat = true
		}
		if b.Type == "moov" && seenMdat {
			fastStart = false
		}
	}
	idx.FastStart = fastStart && idx.HasMoov && idx.HasMdat

	byID := map[uint32]*trackBuilder{}
	for _, b := range builders {
		if b.trackID != 0 {
			byID[b.trackID] = b
		}
	}
	// Probe does not expose track IDs until each track is materialised, so
	// align by order as well and prefer the parsed ID for names.
	for i, pt := range p.Tracks {
		tr := Track{
			TrackID:   pt.TrackID,
			Timescale: pt.Timescale,
			Duration:  pt.Duration,
		}
		if pt.Timescale > 0 {
			tr.DurationNs = scaleToNs(pt.Duration, pt.Timescale)
		}
		if i < len(builders) {
			tr.Handler = builders[i].handler
			tr.Codec = builders[i].codec
		}
		if tr.Codec == "" {
			switch pt.Codec {
			case mp4lib.CodecAVC1:
				tr.Codec = "avc1"
			case mp4lib.CodecMP4A:
				tr.Codec = "mp4a"
			default:
				tr.Codec = "unknown"
			}
		}
		for _, e := range pt.EditList {
			tr.EditList = append(tr.EditList, EditEntry{MediaTime: e.MediaTime, SegmentDuration: e.SegmentDuration})
		}
		tr.SampleCount = len(pt.Samples)
		tr.ChunkCount = len(pt.Chunks)
		for _, s := range pt.Samples {
			tr.TotalSampleBytes += uint64(s.Size)
		}
		if len(pt.Chunks) > 0 {
			tr.FirstSampleAt = pt.Chunks[0].DataOffset
			last := pt.Chunks[len(pt.Chunks)-1]
			end := last.DataOffset
			if tr.SampleCount > 0 {
				end += uint64(pt.Samples[len(pt.Samples)-1].Size)
			}
			tr.LastSampleEnd = end
		}
		idx.Tracks = append(idx.Tracks, tr)
	}
	for _, seg := range p.Segments {
		for i := range idx.Tracks {
			if idx.Tracks[i].TrackID == seg.TrackID {
				idx.Tracks[i].Segments = append(idx.Tracks[i].Segments, Segment{
					TrackID:             seg.TrackID,
					MoofOffset:          seg.MoofOffset,
					BaseMediaDecodeTime: seg.BaseMediaDecodeTime,
					SampleCount:         seg.SampleCount,
					Duration:            seg.Duration,
				})
			}
		}
	}
	_ = byID
}

// scaleToNs converts a count of timescale ticks to nanoseconds, saturating
// rather than overflowing on absurd durations.
func scaleToNs(v uint64, timescale uint32) int64 {
	if timescale == 0 {
		return 0
	}
	// Split whole seconds to avoid overflow on long durations.
	sec := v / uint64(timescale)
	rem := v % uint64(timescale)
	maxSec := uint64(math.MaxInt64) / uint64(clock.Second)
	if sec > maxSec {
		return math.MaxInt64
	}
	ns := int64(sec)*clock.Second + int64(rem)*clock.Second/int64(timescale)
	if ns < 0 {
		return math.MaxInt64
	}
	return ns
}

// computeDigests fills the three independent SHA-256 digests. The meta
// ranges were collected during the walk.
func (idx *Index) computeDigests(r ReadSeekerAt) error {
	content, err := hashRanges(r, idx.MDAT, "content")
	if err != nil {
		return err
	}
	meta, err := hashRanges(r, idx.metaRanges, "metadata")
	if err != nil {
		return err
	}
	idx.ContentDigest = content
	idx.MetadataDigest = meta

	// The container signature is the box-type sequence plus per-track table
	// shape. Sample byte offsets are excluded so a re-wrap that merely
	// relocates mdat does not look like a structural change, while a
	// different chunking, sample count or edit list does.
	h := sha256.New()
	writePart(h, "container")
	for _, t := range idx.topSeq {
		if metadataRoots[t] || paddingTypes[t] {
			continue
		}
		writePart(h, t)
	}
	for _, tr := range idx.Tracks {
		writePart(h, fmt.Sprintf("track:%d:%s:%s:%d:%d:%d", tr.TrackID, tr.Handler, tr.Codec, tr.Timescale, tr.SampleCount, tr.TotalSampleBytes))
		for _, e := range tr.EditList {
			writePart(h, fmt.Sprintf("edit:%d:%d", e.MediaTime, e.SegmentDuration))
		}
		for _, s := range tr.Segments {
			writePart(h, fmt.Sprintf("seg:%d:%d:%d:%d", s.BaseMediaDecodeTime, s.SampleCount, s.Duration, s.MoofOffset))
		}
	}
	idx.ContainerDigest = hex.EncodeToString(h.Sum(nil))
	return nil
}

// hashRanges streams the given ranges through SHA-256. Range boundaries are
// length-prefixed so different splits cannot collide.
// hashRanges streams the given ranges through SHA-256. Range lengths are
// length-prefixed so different splits cannot collide, but byte offsets are
// deliberately excluded: re-wrapping changes where essence lives, not what
// the essence is, so content and metadata digests must survive a remux.
func hashRanges(r io.ReadSeeker, ranges []Range, namespace string) (string, error) {
	h := sha256.New()
	writePart(h, namespace)
	for _, rg := range ranges {
		if rg.End < rg.Start {
			continue
		}
		length := rg.End - rg.Start
		writePart(h, fmt.Sprintf("%d", length))
		if _, err := r.Seek(rg.Start, io.SeekStart); err != nil {
			return "", err
		}
		if _, err := io.CopyN(h, r, length); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func writePart(h io.Writer, s string) {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(len(s)))
	h.Write(b[:])
	io.WriteString(h, s)
}

// Fingerprint builds the version fingerprint from a raw file digest.
func (idx *Index) Fingerprint(rawDigest string) asset.Fingerprint {
	return asset.Fingerprint{
		Path:      idx.Path,
		Size:      idx.Size,
		Raw:       rawDigest,
		Content:   idx.ContentDigest,
		Container: idx.ContainerDigest,
		Metadata:  idx.MetadataDigest,
		Processor: asset.ProcessorVersion,
	}
}

// PrimaryVideo returns the first video track, or the first track.
func (idx *Index) PrimaryVideo() (Track, bool) {
	for _, t := range idx.Tracks {
		if t.Handler == "vide" {
			return t, true
		}
	}
	if len(idx.Tracks) > 0 {
		return idx.Tracks[0], true
	}
	return Track{}, false
}

// IssuesSummary returns stable one-line strings for reports.
func (idx *Index) IssuesSummary() []string {
	out := make([]string, 0, len(idx.Issues))
	for _, is := range idx.Issues {
		out = append(out, is.String())
	}
	return out
}
