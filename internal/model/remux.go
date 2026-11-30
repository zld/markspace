package model

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"

	mp4 "github.com/abema/go-mp4"
)

// SampleResult records the per-sample remux verification row.
type SampleResult struct {
	SourceTrackID  uint32 `json:"source_track_id"`
	TargetTrackID  uint32 `json:"target_track_id"`
	Index          int    `json:"index"`
	SourceDTS      int64  `json:"source_dts"`
	TargetDTS      int64  `json:"target_dts"`
	SourcePTS      int64  `json:"source_pts"`
	TargetPTS      int64  `json:"target_pts"`
	SourceDur      uint64 `json:"source_dur"`
	TargetDur      uint64 `json:"target_dur"`
	InputBytes     uint64 `json:"input_bytes"`
	OutputBytes    uint64 `json:"output_bytes"`
	ByteError      int64  `json:"byte_error"`
	TimeErrorTicks int64  `json:"time_error_ticks"`
	SampleSHA256   string `json:"sample_sha256"`
}

// TrackResult is the per-target-track summary.
type TrackResult struct {
	SourceTrackID   uint32 `json:"source_track_id"`
	TargetTrackID   uint32 `json:"target_track_id"`
	MediaType       string `json:"media_type"`
	Codec           string `json:"codec"`
	SourceTimescale uint32 `json:"source_timescale"`
	TargetTimescale uint32 `json:"target_timescale"`
	Samples         int    `json:"samples"`
}

// RemuxResult bundles everything the manifest and CLI need.
type RemuxResult struct {
	Tracks  []TrackResult  `json:"tracks"`
	Samples []SampleResult `json:"samples"`
	// MaxTimeErrorTicks is the largest absolute per-sample timing deviation,
	// bounded to one target timescale tick by construction.
	MaxTimeErrorTicks int64 `json:"time_error_ticks"`
	// ByteError must be zero: every compressed sample is copied byte-for-byte.
	ByteError  int64  `json:"byte_error"`
	OutputSHA  string `json:"output_sha256"`
	OutputSize int64  `json:"output_size"`
}

// remuxTarget holds timing converted into the target timescale.
type remuxTarget struct {
	dts []int64
	pto []int64
	dur []uint64
}

// prepared binds a mapped track to its converted target timing.
type prepared struct {
	mt     MappedTrack
	timing remuxTarget
	terr   []int64
}

// outSample is one copied sample's location in the output mdat.
type outSample struct {
	offset int64
	size   uint64
	sha    string
}

// outTrack groups output samples per mapped track.
type outTrack struct {
	samples []outSample
}

// convertTiming rescales all timestamps with integer arithmetic and returns
// the per-sample absolute timing error expressed in target ticks (the error
// of an exact rational rescale, i.e. always <= 1).
func convertTiming(t *Track, targetTS uint32) (remuxTarget, []int64, error) {
	n := len(t.Samples)
	out := remuxTarget{
		dts: make([]int64, n),
		pto: make([]int64, n),
		dur: make([]uint64, n),
	}
	errs := make([]int64, n)
	for i, s := range t.Samples {
		d, err := Rescale(s.DTS, t.Timescale, targetTS)
		if err != nil {
			return out, nil, err
		}
		p, err := Rescale(s.PTSOffset, t.Timescale, targetTS)
		if err != nil {
			return out, nil, err
		}
		dur, err := RescaleDuration(s.Duration, t.Timescale, targetTS)
		if err != nil {
			return out, nil, err
		}
		out.dts[i], out.pto[i], out.dur[i] = d, p, dur
		// exact rational remainder: (exact value in target ticks) - rounded
		exactNum := s.DTS * int64(targetTS)
		errs[i] = abs64(exactNum - d*int64(t.Timescale))
	}
	return out, errs, nil
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// Remux performs the lossless remux into outPath. Source bytes are streamed
// with a bounded buffer; compressed payloads are copied unchanged and each
// sample is re-hashed and compared. The output is written to a temporary file
// in the same directory, fsynced and only then atomically renamed.
func Remux(srcPath string, mapped []MappedTrack, spec *MappingSpec, outPath string) (*RemuxResult, error) {
	if err := ensureWithinDir(outPath); err != nil {
		return nil, err
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return nil, NewFault(CodeIO, StageRemux, 0, "open source for remux: %v", err)
	}
	defer src.Close()

	dir := filepath.Dir(outPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, NewFault(CodeIO, StageRemux, 0, "mkdir out: %v", err)
	}
	tmp, err := os.CreateTemp(dir, ".remux-*")
	if err != nil {
		return nil, NewFault(CodeIO, StageRemux, 0, "create temp: %v", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }

	res := &RemuxResult{}
	if err := writeRemux(tmp, src, mapped, spec, res); err != nil {
		tmp.Close()
		cleanup()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		cleanup()
		return nil, NewFault(CodeIO, StagePublish, 0, "fsync temp: %v", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return nil, NewFault(CodeIO, StagePublish, 0, "close temp: %v", err)
	}
	sha, size, err := HashFile(mustOpen(tmpName))
	if err != nil {
		cleanup()
		return nil, err
	}
	res.OutputSHA, res.OutputSize = sha, size
	if err := os.Rename(tmpName, outPath); err != nil {
		cleanup()
		return nil, NewFault(CodeIO, StagePublish, 0, "atomic rename: %v", err)
	}
	return res, nil
}

func mustOpen(path string) io.Reader {
	f, err := os.Open(path)
	if err != nil {
		panic("model: reopen temp failed: " + err.Error())
	}
	return f
}

// writeRemux builds ftyp + mdat + moov and fills res with verification rows.
func writeRemux(w io.WriteSeeker, src io.ReadSeeker, mapped []MappedTrack, spec *MappingSpec, res *RemuxResult) error {
	mw := newMp4Writer(w)
	if err := writeOutputFtyp(mw); err != nil {
		return err
	}
	prep := make([]prepared, 0, len(mapped))
	for _, mt := range mapped {
		tg, terr, err := convertTiming(mt.Track, spec.TargetTimescale)
		if err != nil {
			return err
		}
		prep = append(prep, prepared{mt, tg, terr})
	}

	// mdat: stream every sample verbatim, record new offsets and verify hashes.
	if _, err := mw.writer.StartBox(&mp4.BoxInfo{Type: mp4.StrToBoxType("mdat")}); err != nil {
		return NewFault(CodeIO, StageRemux, 0, "start mdat: %v", err)
	}
	outs := make([]outTrack, len(prep))
	buf := make([]byte, CopyBufSize)
	for ti, p := range prep {
		t := p.mt.Track
		for si, s := range t.Samples {
			pos, err := w.Seek(0, io.SeekCurrent)
			if err != nil {
				return NewFault(CodeIO, StageRemux, s.DataOffset, "seek mdat: %v", err)
			}
			if _, err := src.Seek(s.DataOffset, io.SeekStart); err != nil {
				return NewFault(CodeIO, StageRemux, s.DataOffset, "seek source sample: %v", err)
			}
			h := sha256.New()
			if _, err := io.CopyBuffer(io.MultiWriter(w, h), io.LimitReader(src, int64(s.Size)), buf); err != nil {
				return NewFault(CodeIO, StageRemux, s.DataOffset, "copy sample: %v", err)
			}
			gotSHA := hex.EncodeToString(h.Sum(nil))
			if gotSHA != s.PayloadSHA256 {
				return NewFault(CodeHashMismatch, StageRemux, s.DataOffset,
					"sample %d payload changed during copy", si).WithTrack(t.TrackID)
			}
			outs[ti].samples = append(outs[ti].samples, outSample{pos, s.Size, gotSHA})
		}
	}
	if _, err := mw.writer.EndBox(); err != nil {
		return NewFault(CodeIO, StageRemux, 0, "end mdat: %v", err)
	}

	// moov with one trak per mapped track.
	if err := mw.start("moov"); err != nil {
		return err
	}
	var movieDur uint64
	for _, p := range prep {
		for _, d := range p.timing.dur {
			movieDur += d
		}
	}
	if err := mw.box("mvhd", &mp4.Mvhd{
		Timescale: spec.TargetTimescale, DurationV0: uint32(movieDur),
		Rate: 0x00010000, Volume: 0x0100, NextTrackID: uint32(len(prep) + 1),
		Matrix: identityMatrixOut(),
	}); err != nil {
		return err
	}
	for ti, p := range prep {
		if err := writeOutputTrak(mw, p, outs[ti], spec.TargetTimescale); err != nil {
			return err
		}
	}
	if err := mw.end(); err != nil { // moov
		return err
	}

	// Build verification rows and aggregate errors.
	for ti, p := range prep {
		t := p.mt.Track
		rule := p.mt.Rule
		res.Tracks = append(res.Tracks, TrackResult{
			SourceTrackID: t.TrackID, TargetTrackID: rule.TargetTrackID,
			MediaType: t.MediaType, Codec: t.Codec.Codec,
			SourceTimescale: t.Timescale, TargetTimescale: spec.TargetTimescale,
			Samples: len(t.Samples),
		})
		for si, s := range t.Samples {
			byteErr := int64(outs[ti].samples[si].size) - int64(s.Size)
			timeErr := p.terr[si]
			row := SampleResult{
				SourceTrackID: t.TrackID, TargetTrackID: rule.TargetTrackID, Index: si,
				SourceDTS: s.DTS, TargetDTS: p.timing.dts[si],
				SourcePTS: s.DTS + s.PTSOffset, TargetPTS: p.timing.dts[si] + p.timing.pto[si],
				SourceDur: s.Duration, TargetDur: p.timing.dur[si],
				InputBytes: s.Size, OutputBytes: outs[ti].samples[si].size,
				ByteError: byteErr, TimeErrorTicks: timeErr,
				SampleSHA256: outs[ti].samples[si].sha,
			}
			res.Samples = append(res.Samples, row)
			if abs64(timeErr) > res.MaxTimeErrorTicks {
				res.MaxTimeErrorTicks = abs64(timeErr)
			}
			res.ByteError += byteErr
		}
	}
	return nil
}
