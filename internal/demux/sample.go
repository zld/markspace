// Package demux reads container files into a neutral sample model while
// preserving each sample's original byte range.
//
// Payloads are never decoded. The demuxer records where every compressed
// sample lives in the input and reads it on demand, bounded by
// Options.MaxSampleSize, so handing a long recording between nodes never needs
// the whole media in memory.
package demux

import (
	"fmt"
	"io"

	"mediacross/internal/report"
)

// Format is a container family. The manifest declares it, and the demuxer
// verifies the file matches.
type Format string

const (
	FormatMP4   Format = "mp4"
	FormatMOV   Format = "mov"
	FormatTS    Format = "ts"
	FormatRTPTS Format = "rtp+ts"
)

// ParseFormat validates a manifest-declared format name.
func ParseFormat(s string) (Format, error) {
	switch Format(s) {
	case FormatMP4, FormatMOV, FormatTS, FormatRTPTS:
		return Format(s), nil
	default:
		return "", report.New(report.StageManifest, report.ClassUnsupportedFormat,
			"format %q is not supported", s)
	}
}

// Kind distinguishes the media handler of a track.
type Kind string

const (
	KindVideo Kind = "video"
	KindAudio Kind = "audio"
)

// DefaultMaxSampleSize is the per-sample payload ceiling. Anything larger is
// refused rather than buffered.
const DefaultMaxSampleSize = 32 << 20

// Options bounds resources used while demuxing.
type Options struct {
	// MaxSampleSize is the largest payload, in bytes, the demuxer will read.
	MaxSampleSize int64
	// TSClockHz is the MPEG-TS presentation clock. It is 90000 in practice and
	// configurable only to keep the model explicit.
	TSClockHz uint32
}

// DefaultOptions returns the production resource bounds.
func DefaultOptions() Options {
	return Options{MaxSampleSize: DefaultMaxSampleSize, TSClockHz: 90000}
}

func (o Options) withDefaults() Options {
	if o.MaxSampleSize <= 0 {
		o.MaxSampleSize = DefaultMaxSampleSize
	}
	if o.TSClockHz == 0 {
		o.TSClockHz = 90000
	}
	return o
}

// Sample is one compressed sample in input order. Offset and Size delimit its
// bytes inside the source file.
type Sample struct {
	Index     int
	Offset    int64
	Size      int64
	DTS       int64 // decode time in the track timescale, before edits
	PTS       int64 // composition time in the track timescale, after wrap repair
	RawPTS    int64 // composition time exactly as read, before wrap repair
	Duration  int64
	Sync      bool
	DescIndex uint32
}

// Edit is one MP4 edit list entry. Duration is in the movie timescale;
// MediaTime is in the track timescale and is -1 for an empty edit.
type Edit struct {
	Duration  int64
	MediaTime int64
	RateInt   int16
	RateFrac  int16
}

// Empty reports whether the edit is an empty edit.
func (e Edit) Empty() bool { return e.MediaTime < 0 }

// Track is a demuxed track and its complete sample table.
type Track struct {
	ID         uint32
	Kind       Kind
	Codec      string
	Timescale  uint32
	Duration   int64
	Width      int
	Height     int
	Channels   int
	SampleRate int

	Samples []Sample

	// SampleEntry is the raw stsd entry box (including its 8-byte header).
	// Remuxing copies it verbatim so decoding configuration crosses the
	// pipeline without re-encoding or regeneration.
	SampleEntry []byte

	// Edits carries the source edit list, in file order.
	Edits []Edit
	// MovieTimescale is the mvhd timescale, needed to resolve empty edits.
	MovieTimescale uint32
}

// SyncAt returns whether the sample at index is a sync sample.
func (t *Track) SyncAt(i int) bool {
	if i < 0 || i >= len(t.Samples) {
		return false
	}
	return t.Samples[i].Sync
}

// Asset is a demuxed source. Payload reads go through the asset so the caller
// never needs to retain the whole file.
type Asset struct {
	SourceID string
	Format   Format
	Declared Format
	Brand    string
	Tracks   []*Track

	// MovieTimescale is the container-level timescale (mvhd); zero for
	// stream-derived inputs that carry their own clock.
	MovieTimescale uint32

	ra     io.ReaderAt
	closer io.Closer
	size   int64
	opts   Options

	// payloads holds already-materialised sample bodies for stream-derived
	// inputs (MPEG-TS, RTP) whose bytes are not addressable by offset.
	payloads map[uint32][][]byte
}

// Size returns the input size in bytes.
func (a *Asset) Size() int64 { return a.size }

// Close releases the underlying file.
func (a *Asset) Close() error {
	if a.closer != nil {
		return a.closer.Close()
	}
	return nil
}

// TrackByID finds a track by its container track id.
func (a *Asset) TrackByID(id uint32) *Track {
	for _, t := range a.Tracks {
		if t.ID == id {
			return t
		}
	}
	return nil
}

// ReadSample returns a copy of a sample's compressed payload. The returned
// slice is owned by the caller.
func (a *Asset) ReadSample(t *Track, s Sample) ([]byte, error) {
	if bufs, ok := a.payloads[t.ID]; ok {
		if s.Index < 0 || s.Index >= len(bufs) {
			return nil, report.New(report.StageDemux, report.ClassSampleTable,
				"sample index %d is outside the payload table", s.Index).
				WithSource(a.SourceID).WithTrack(t.ID).WithSample(int64(s.Index))
		}
		if int64(len(bufs[s.Index])) != s.Size {
			return nil, report.New(report.StageDemux, report.ClassSampleTable,
				"sample %d payload is %d bytes, table says %d",
				s.Index, len(bufs[s.Index]), s.Size).
				WithSource(a.SourceID).WithTrack(t.ID).WithSample(int64(s.Index))
		}
		out := make([]byte, len(bufs[s.Index]))
		copy(out, bufs[s.Index])
		return out, nil
	}
	if s.Size < 0 {
		return nil, report.New(report.StageDemux, report.ClassSampleTable,
			"negative sample size %d", s.Size).WithSource(a.SourceID).WithTrack(t.ID).WithSample(int64(s.Index))
	}
	if s.Size > a.opts.MaxSampleSize {
		return nil, report.New(report.StageDemux, report.ClassSampleTooLarge,
			"sample payload %d exceeds limit %d", s.Size, a.opts.MaxSampleSize).
			WithSource(a.SourceID).WithTrack(t.ID).WithSample(int64(s.Index)).
			WithInputOffset(s.Offset)
	}
	if s.Offset < 0 || s.Offset+s.Size > a.size {
		return nil, report.New(report.StageDemux, report.ClassTruncated,
			"sample %d+%d extends past end of input %d", s.Offset, s.Size, a.size).
			WithSource(a.SourceID).WithTrack(t.ID).WithSample(int64(s.Index)).
			WithInputOffset(s.Offset)
	}
	buf := make([]byte, s.Size)
	if _, err := io.ReadFull(io.NewSectionReader(a.ra, s.Offset, s.Size), buf); err != nil {
		return nil, report.New(report.StageDemux, report.ClassTruncated,
			"short read of sample payload").
			WithSource(a.SourceID).WithTrack(t.ID).WithSample(int64(s.Index)).
			WithInputOffset(s.Offset).Wrap(err)
	}
	return buf, nil
}

// CodecInfo describes a losslessly remuxable codec.
type CodecInfo struct {
	Name string
	Kind Kind
}

// supportedCodecs is the closed remux allowlist. Adding a codec here is a
// deliberate statement that its compressed samples can be copied unchanged.
var supportedCodecs = map[string]CodecInfo{
	"avc1": {Name: "avc1", Kind: KindVideo},
	"avc3": {Name: "avc3", Kind: KindVideo},
	"hvc1": {Name: "hvc1", Kind: KindVideo},
	"hev1": {Name: "hev1", Kind: KindVideo},
	"mp4a": {Name: "mp4a", Kind: KindAudio},
}

// LookupCodec resolves a sample-entry fourcc to a supported codec.
func LookupCodec(fourcc string) (CodecInfo, bool) {
	info, ok := supportedCodecs[fourcc]
	return info, ok
}

// CodecForKind reports whether a codec is supported for the given handler kind.
func CodecForKind(fourcc string, kind Kind) (CodecInfo, error) {
	info, ok := supportedCodecs[fourcc]
	if !ok {
		return CodecInfo{}, report.New(report.StageDemux, report.ClassUnsupportedCodec,
			"codec %q is not in the lossless remux allowlist", fourcc)
	}
	if kind != "" && info.Kind != kind {
		return CodecInfo{}, report.New(report.StageDemux, report.ClassUnsupportedCodec,
			"codec %q carries %s, not declared %s", fourcc, info.Kind, kind)
	}
	return info, nil
}

// FourCC renders a 4-byte code as a printable string.
func FourCC(b []byte) string {
	if len(b) < 4 {
		return string(b)
	}
	return string(b[:4])
}

// Describe renders a track for diagnostics without any path data.
func (t *Track) Describe() string {
	return fmt.Sprintf("track=%d kind=%s codec=%s timescale=%d samples=%d",
		t.ID, t.Kind, t.Codec, t.Timescale, len(t.Samples))
}
