package mux

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"

	mp4 "github.com/abema/go-mp4"

	"mediacross/internal/clock"
	"mediacross/internal/demux"
	"mediacross/internal/report"
)

// TrackSource is one output track and the sample sequence that feeds it.
type TrackSource struct {
	// ID is the output track id.
	ID uint32
	// Kind and Codec must match the source; the muxer copies the source's
	// sample entry verbatim rather than regenerating decoder configuration.
	Kind  demux.Kind
	Codec string

	// Timescale is the output media timescale.
	Timescale uint32
	// MovieTimescale is the mvhd timescale.
	MovieTimescale uint32

	// SampleEntry is the raw stsd entry box, copied byte for byte.
	SampleEntry []byte

	// Timeline is the ordered output samples with their provenance.
	Timeline []TimelineItem

	// Edits is the source edit list, re-emitted unchanged.
	Edits []demux.Edit
	// EditMovieScale is the movie timescale the edits were authored in.
	EditMovieScale uint32

	Width, Height   int
	Channels        int
	AudioSampleRate int
}

// TimelineItem couples one sample with its already-computed output timestamp
// and its originating asset.
type TimelineItem struct {
	Asset  *demux.Asset
	Track  *demux.Track
	Source string
	Index  int
	Sample demux.Sample
	TS     clock.Timestamp
}

// Options controls output placement.
type Options struct {
	// TempDir is where the intermediate file is written before the atomic
	// rename. Empty means the destination directory, which guarantees the
	// rename stays within one filesystem. Pointing this at a different
	// filesystem makes the rename non-atomic and is not recommended.
	TempDir string
	// MovieTimescale overrides the mvhd timescale when non-zero.
	MovieTimescale uint32
}

// Result reports what was written and the provenance of every sample.
type Result struct {
	Path     string
	Size     int64
	SHA256   string
	Samples  []Provenance
	Duration clock.Rational
}

// Write assembles the MP4 at dest. The output is written to a temporary file in
// the same directory and renamed into place only after the file is complete and
// synced, so a failure never leaves a partial destination behind.
func Write(dest string, tracks []TrackSource, opts Options) (*Result, error) {
	if len(tracks) == 0 {
		return nil, report.New(report.StageMux, report.ClassMissingTrack, "no output tracks")
	}
	dir := filepath.Dir(dest)
	tmpDir := opts.TempDir
	if tmpDir == "" {
		tmpDir = dir
	}
	tmp, err := os.CreateTemp(tmpDir, ".mediacross-*.mp4")
	if err != nil {
		return nil, report.New(report.StageMux, report.ClassIO, "cannot create temporary output").Wrap(err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()

	res, err := writeTo(tmp, tracks, opts)
	if err != nil {
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		return nil, report.New(report.StageMux, report.ClassIO, "cannot sync output").Wrap(err)
	}
	if err := tmp.Close(); err != nil {
		return nil, report.New(report.StageMux, report.ClassIO, "cannot close output").Wrap(err)
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return nil, report.New(report.StageMux, report.ClassIO, "cannot replace output atomically").Wrap(err)
	}
	committed = true
	res.Path = dest
	return res, nil
}

func writeTo(w io.WriteSeeker, tracks []TrackSource, opts Options) (*Result, error) {
	movieScale := opts.MovieTimescale
	if movieScale == 0 {
		for _, t := range tracks {
			if movieScale == 0 && t.MovieTimescale > 0 {
				movieScale = t.MovieTimescale
			}
		}
	}
	if movieScale == 0 {
		movieScale = 1000
	}
	if err := validateTracks(tracks); err != nil {
		return nil, err
	}

	ftyp := buildFtyp()
	// The output is ftyp, mdat, moov. Sample payloads start immediately after
	// the mdat header, so chunk offsets are known before the sample table is
	// serialised.
	dataStart := int64(len(ftyp) + 8)
	layout, err := buildLayout(tracks, movieScale, dataStart)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(ftyp); err != nil {
		return nil, report.New(report.StageMux, report.ClassIO, "cannot write ftyp").Wrap(err)
	}

	// Provenance and the sample table both need the payload sizes and hashes.
	// Collect those (small, fixed-size records), but do not retain the payload
	// bytes themselves: the mdat is streamed one bounded sample at a time.
	provenance := make([]Provenance, 0, layout.sampleCount)
	totalPayload := int64(0)
	for _, tr := range tracks {
		for trackIdx, item := range tr.Timeline {
			buf, err := item.Asset.ReadSample(item.Track, item.Sample)
			if err != nil {
				return nil, err
			}
			outPTS, err := outputPTS(item, tr.Timescale)
			if err != nil {
				return nil, err
			}
			prov := Provenance{
				Source:       item.Source,
				SourceTrack:  item.Track.ID,
				SourceSample: item.Index,
				OutputTrack:  tr.ID,
				OutputSample: trackIdx,
				InputOffset:  item.Sample.Offset,
				Size:         int64(len(buf)),
				PTSRaw:       item.Sample.RawPTS,
				PTSFixed:     outPTS,
				SHA256:       hashBytes(buf),
			}
			provenance = append(provenance, prov)
			totalPayload += int64(len(buf))
		}
	}

	mdatLen := totalPayload
	if mdatLen+8 > math.MaxUint32 {
		return nil, report.New(report.StageMux, report.ClassSampleTooLarge,
			"output mdat %d bytes exceeds 32-bit box size", mdatLen+8)
	}
	hdr := make([]byte, 8)
	binary.BigEndian.PutUint32(hdr[0:], uint32(mdatLen+8))
	copy(hdr[4:], "mdat")
	if _, err := w.Write(hdr); err != nil {
		return nil, report.New(report.StageMux, report.ClassIO, "cannot write mdat header").Wrap(err)
	}
	fileOff := dataStart
	pIdx := 0
	for _, tr := range tracks {
		for trackIdx, item := range tr.Timeline {
			buf, err := item.Asset.ReadSample(item.Track, item.Sample)
			if err != nil {
				return nil, err
			}
			if _, err := w.Write(buf); err != nil {
				return nil, report.New(report.StageMux, report.ClassIO,
					"cannot write sample payload").Wrap(err)
			}
			provenance[pIdx].OutputOffset = fileOff
			provenance[pIdx].OutputSample = trackIdx
			fileOff += int64(len(buf))
			pIdx++
		}
	}
	if _, err := w.Write(layout.moov); err != nil {
		return nil, report.New(report.StageMux, report.ClassIO, "cannot write moov").Wrap(err)
	}

	end, err := w.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, report.New(report.StageMux, report.ClassIO, "cannot measure output").Wrap(err)
	}
	sum, err := seekerSHA256(w.(io.ReadSeeker), end)
	if err != nil {
		return nil, err
	}
	return &Result{Size: end, SHA256: sum, Samples: provenance, Duration: layout.duration}, nil
}

// Provenance is the auditable origin of one output sample.
type Provenance struct {
	Source       string
	SourceTrack  uint32
	SourceSample int
	OutputTrack  uint32
	OutputSample int
	OutputOffset int64
	InputOffset  int64
	Size         int64
	PTSRaw       int64
	PTSFixed     int64
	SHA256       string
}

type layout struct {
	moov        []byte
	duration    clock.Rational
	sampleCount int
}

// buildLayout writes ftyp-compatible moov bytes. dataStart is the absolute
// file offset of the first mdat payload byte.
func buildLayout(tracks []TrackSource, movieScale uint32, dataStart int64) (*layout, error) {
	children := make([][]byte, 0, len(tracks)+1)
	var maxDur clock.Rational
	cursor := dataStart
	sampleCount := 0
	for _, tr := range tracks {
		if len(tr.Timeline) == 0 {
			return nil, report.New(report.StageMux, report.ClassMissingTrack,
				"output track %d has no samples", tr.ID).WithTrack(tr.ID)
		}
		// Offsets for this track's samples in the mdat body.
		offsets := make([]uint32, len(tr.Timeline))
		sizes := make([]uint32, len(tr.Timeline))
		for i := range tr.Timeline {
			if cursor >= math.MaxUint32 {
				return nil, report.New(report.StageMux, report.ClassSampleTooLarge,
					"output chunk offset %d exceeds 32-bit stco range", cursor).WithTrack(tr.ID)
			}
			offsets[i] = uint32(cursor)
			sizes[i] = uint32(tr.Timeline[i].Sample.Size)
			cursor += tr.Timeline[i].Sample.Size
		}
		sampleCount += len(tr.Timeline)
		dur, err := trackDuration(tr)
		if err != nil {
			return nil, err
		}
		if dur.Cmp(maxDur) > 0 {
			maxDur = dur
		}
		trak, err := buildTrak(tr, offsets, sizes, movieScale)
		if err != nil {
			return nil, err
		}
		children = append(children, trak)
	}
	mvhdDur, err := maxDur.RescaleRounded(movieScale)
	if err != nil {
		return nil, report.AsFault(err)
	}
	mvhd := &mp4.Mvhd{
		Timescale:   movieScale,
		DurationV0:  uint32(mvhdDur),
		Rate:        0x00010000,
		Volume:      0x0100,
		Matrix:      identityMatrix(),
		NextTrackID: uint32(len(tracks) + 1),
	}
	parts := append([][]byte{marshalBox(mvhd)}, children...)
	return &layout{moov: wrapBox("moov", bytes.Join(parts, nil)), duration: maxDur, sampleCount: sampleCount}, nil
}

func trackDuration(tr TrackSource) (clock.Rational, error) {
	last := tr.Timeline[len(tr.Timeline)-1]
	v, err := clock.NewTimestamp(last.Sample.PTS, tr.Timescale)
	if err != nil {
		return clock.Rational{}, report.AsFault(err).WithTrack(tr.ID)
	}
	media, err := v.MediaValue()
	if err != nil {
		return clock.Rational{}, err
	}
	dur, err := clock.NewRational(last.Sample.Duration, int64(tr.Timescale))
	if err != nil {
		return clock.Rational{}, err
	}
	return media.Add(dur)
}

func buildTrak(tr TrackSource, offsets, sizes []uint32, movieScale uint32) ([]byte, error) {
	children := [][]byte{}
	tkhd := &mp4.Tkhd{
		TrackID:    tr.ID,
		DurationV0: 0,
		Matrix:     identityMatrix(),
	}
	if tr.Kind == demux.KindAudio {
		tkhd.Volume = 0x0100
	} else {
		tkhd.Width = uint32(tr.Width) << 16
		tkhd.Height = uint32(tr.Height) << 16
	}
	children = append(children, marshalBox(tkhd))
	if len(tr.Edits) > 0 {
		editScale := tr.EditMovieScale
		if editScale == 0 {
			editScale = movieScale
		}
		elst := &mp4.Elst{EntryCount: uint32(len(tr.Edits))}
		for _, e := range tr.Edits {
			elst.Entries = append(elst.Entries, mp4.ElstEntry{
				SegmentDurationV0: uint32(e.Duration),
				MediaTimeV0:       int32(e.MediaTime),
				MediaRateInteger:  e.RateInt,
				MediaRateFraction: e.RateFrac,
			})
		}
		children = append(children, wrapBox("edts", marshalBox(elst)))
	}
	mdhd := &mp4.Mdhd{
		Timescale:  tr.Timescale,
		DurationV0: 0,
		Language:   [3]byte{'u', 'n', 'd'},
	}
	handler := "vide"
	if tr.Kind == demux.KindAudio {
		handler = "soun"
	}
	hdlr := &mp4.Hdlr{HandlerType: fourcc(handler), Name: "mediacross"}
	stbl, err := buildStbl(tr, offsets, sizes)
	if err != nil {
		return nil, err
	}
	children = append(children, wrapBox("mdia", bytes.Join([][]byte{
		marshalBox(mdhd),
		marshalBox(hdlr),
		wrapBox("minf", wrapBox("stbl", stbl)),
	}, nil)))
	return wrapBox("trak", bytes.Join(children, nil)), nil
}

func buildStbl(tr TrackSource, offsets, sizes []uint32) ([]byte, error) {
	children := [][]byte{}
	stsd := &mp4.Stsd{EntryCount: 1}
	head := marshalBox(stsd)
	stsdBytes := append(append([]byte(nil), head...), tr.SampleEntry...)
	binary.BigEndian.PutUint32(stsdBytes[0:], uint32(len(stsdBytes)))
	children = append(children, stsdBytes)

	// Reconstruct the decode timeline from the output presentation timestamps
	// and each sample's original composition offset. stts carries the decode
	// deltas (so a source-switch gap is preserved), and ctts carries the
	// composition offset, so the planned presentation time is reproduced
	// exactly rather than approximated.
	dts := make([]int64, len(tr.Timeline))
	comp := make([]int64, len(tr.Timeline))
	var outputPTSPrev int64
	for i, item := range tr.Timeline {
		pts, err := outputPTS(item, tr.Timescale)
		if err != nil {
			return nil, err
		}
		// The composition offset is expressed in source ticks in the demux
		// table, so convert it to the output track's timescale before use.
		srcDTS := item.Sample.DTS
		dBase := clock.FromInt(srcDTS)
		if item.Track.Timescale != 0 {
			if r, err := clock.NewRational(srcDTS, int64(item.Track.Timescale)); err == nil {
				dBase = r
			}
		}
		dOut, err := dBase.RescaleRounded(tr.Timescale)
		if err != nil {
			return nil, report.AsFault(err)
		}
		c := pts - dOut
		if c < 0 {
			c = 0
		}
		d := pts - c
		if d < 0 {
			d = 0
		}
		dts[i], comp[i] = d, c
		if i > 0 && d <= dts[i-1] {
			return nil, report.New(report.StageMux, report.ClassInvalidTimestamp,
				"output decode time %d is not after %d", d, dts[i-1]).
				WithTrack(tr.ID).WithSample(int64(i))
		}
		if i > 0 && pts <= outputPTSPrev {
			return nil, report.New(report.StageMux, report.ClassInvalidTimestamp,
				"output presentation time %d is not after %d", pts, outputPTSPrev).
				WithTrack(tr.ID).WithSample(int64(i))
		}
		outputPTSPrev = pts
	}

	stts := &mp4.Stts{}
	appendDelta := func(count, delta uint32) {
		if n := len(stts.Entries); n > 0 && stts.Entries[n-1].SampleDelta == delta {
			stts.Entries[n-1].SampleCount += count
			return
		}
		stts.Entries = append(stts.Entries, mp4.SttsEntry{SampleCount: count, SampleDelta: delta})
	}
	// MP4 decode time starts at zero for the first sample, so the first sample's
	// decode time must already be zero; any media origin belongs in the edit
	// list. Each stts delta is then the gap to the next decode time; the final
	// delta is the last sample's real duration, which fixes the file length.
	if len(tr.Timeline) > 0 && dts[0] != 0 {
		return nil, report.New(report.StageMux, report.ClassTimebaseAmbiguity,
			"first output sample has non-zero decode time %d; a media origin must be "+
				"carried by an edit list", dts[0]).WithTrack(tr.ID)
	}
	for i := range tr.Timeline {
		var delta int64
		if i < len(tr.Timeline)-1 {
			delta = dts[i+1] - dts[i]
		} else {
			// The last sample's duration fixes the file length, so convert it
			// from its source timescale to the output track's timescale.
			dur := tr.Timeline[i].Sample.Duration
			base := clock.FromInt(dur)
			if tr.Timeline[i].Track.Timescale != 0 {
				if r, err := clock.NewRational(dur, int64(tr.Timeline[i].Track.Timescale)); err == nil {
					base = r
				}
			}
			scaled, err := base.RescaleRounded(tr.Timescale)
			if err != nil {
				return nil, report.AsFault(err)
			}
			delta = scaled
		}
		if delta < 0 {
			return nil, report.New(report.StageMux, report.ClassInvalidTimestamp,
				"sample %d has negative decode duration", i).WithTrack(tr.ID).WithSample(int64(i))
		}
		appendDelta(1, uint32(delta))
	}
	stts.EntryCount = uint32(len(stts.Entries))
	children = append(children, marshalBox(stts))

	// ctts is written only when a composition offset is present.
	needsCtts := false
	for _, c := range comp {
		if c != 0 {
			needsCtts = true
			break
		}
	}
	if needsCtts {
		ctts := &mp4.Ctts{FullBox: mp4.FullBox{Version: 1}}
		for _, c := range comp {
			if n := len(ctts.Entries); n > 0 && ctts.Entries[n-1].SampleOffsetV1 == int32(c) {
				ctts.Entries[n-1].SampleCount++
				continue
			}
			ctts.Entries = append(ctts.Entries, mp4.CttsEntry{SampleCount: 1, SampleOffsetV1: int32(c)})
		}
		ctts.EntryCount = uint32(len(ctts.Entries))
		children = append(children, marshalBox(ctts))
	}

	// One chunk per sample keeps offsets exact and avoids compaction errors.
	stsc := &mp4.Stsc{EntryCount: 1, Entries: []mp4.StscEntry{{
		FirstChunk: 1, SamplesPerChunk: 1, SampleDescriptionIndex: 1,
	}}}
	children = append(children, marshalBox(stsc))
	children = append(children, marshalBox(&mp4.Stsz{SampleCount: uint32(len(sizes)), EntrySize: sizes}))
	children = append(children, marshalBox(&mp4.Stco{EntryCount: uint32(len(offsets)), ChunkOffset: offsets}))
	return bytes.Join(children, nil), nil
}

// outputPTS renders a timeline item's presentation time at the track's own
// timescale, which is the value the sample table must reproduce.
func outputPTS(item TimelineItem, trackScale uint32) (int64, error) {
	v, err := item.TS.MediaValue()
	if err != nil {
		return 0, err
	}
	ticks, err := v.RescaleRounded(trackScale)
	if err != nil {
		return 0, report.AsFault(err).WithSource(item.Source).WithTrack(item.Track.ID).
			WithSample(int64(item.Index))
	}
	return ticks, nil
}

func marshalBox(box mp4.IImmutableBox) []byte {
	var buf bytes.Buffer
	if _, err := mp4.Marshal(&buf, box, mp4.Context{}); err != nil {
		panic(fmt.Sprintf("mux: marshal %s: %v", box.GetType().String(), err))
	}
	return wrapBox(box.GetType().String(), buf.Bytes())
}

func wrapBox(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:], uint32(len(out)))
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

func buildFtyp() []byte {
	brands := []string{"isom", "iso2", "mp41"}
	out := make([]byte, 16+4*len(brands))
	binary.BigEndian.PutUint32(out[0:], uint32(len(out)))
	copy(out[4:8], "ftyp")
	copy(out[8:12], "isom")
	binary.BigEndian.PutUint32(out[12:], 0x200)
	for i, b := range brands {
		copy(out[16+4*i:], b)
	}
	return out
}

func identityMatrix() [9]int32 {
	return [9]int32{0x00010000, 0, 0, 0, 0x00010000, 0, 0, 0, 0x40000000}
}

func fourcc(s string) [4]byte {
	var out [4]byte
	copy(out[:], s)
	return out
}
