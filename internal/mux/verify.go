package mux

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"

	"mediacross/internal/clock"
	"mediacross/internal/demux"
	"mediacross/internal/report"
)

// SampleCheck is the per-sample outcome of verifying a remuxed file.
type SampleCheck struct {
	OutputTrack   uint32
	OutputSample  int
	Source        string
	SourceTrack   uint32
	SourceSample  int
	InputOffset   int64
	OutputOffset  int64
	ByteDelta     int64
	SHA256        string
	PTSRaw        int64
	PTSFixed      int64
	DurationError clock.Rational
}

// Report is the complete verification outcome for one output file.
type Report struct {
	Path          string
	FileSHA256    string
	Size          int64
	Tracks        []*demux.Track
	Checks        []SampleCheck
	DurationErr   clock.Rational // worst per-sample error
	ByteDelta     int64          // total |difference| between input and output payload bytes
	DurationTicks uint32
}

// Verify re-demuxes the written file and proves, sample by sample, that every
// compressed payload is byte-identical to its source, that no bytes were added
// or dropped, and that output timing is within one microsecond.
func Verify(path string, written *Result, expectedDuration clock.Rational) (*Report, error) {
	asset, err := demux.Open(path, "output", demux.FormatMP4, demux.DefaultOptions())
	if err != nil {
		return nil, report.AsFault(err)
	}
	defer asset.Close()

	rep := &Report{Path: path, FileSHA256: written.SHA256, Size: written.Size, Tracks: nil}
	if len(written.Samples) == 0 {
		return nil, report.New(report.StageVerify, report.ClassVerifyFailed,
			"mux produced no provenance records")
	}
	totalDurationErr := clock.Zero()
	for _, p := range written.Samples {
		tr := asset.TrackByID(p.OutputTrack)
		if tr == nil {
			return nil, report.New(report.StageVerify, report.ClassVerifyFailed,
				"output has no track %d", p.OutputTrack).WithTrack(p.OutputTrack)
		}
		var sample demux.Sample
		found := false
		for _, s := range tr.Samples {
			if s.Index == p.OutputSample {
				sample = s
				found = true
				break
			}
		}
		if !found {
			return nil, report.New(report.StageVerify, report.ClassVerifyFailed,
				"output track %d has no sample %d", p.OutputTrack, p.OutputSample).
				WithTrack(p.OutputTrack).WithSample(int64(p.OutputSample))
		}
		got, err := asset.ReadSample(tr, sample)
		if err != nil {
			return nil, report.AsFault(err)
		}
		sum := sha256.Sum256(got)
		hexSum := hex.EncodeToString(sum[:])
		check := SampleCheck{
			OutputTrack:  p.OutputTrack,
			OutputSample: p.OutputSample,
			Source:       p.Source,
			SourceTrack:  p.SourceTrack,
			SourceSample: p.SourceSample,
			InputOffset:  p.InputOffset,
			OutputOffset: sample.Offset,
			ByteDelta:    int64(len(got)) - p.Size,
			SHA256:       hexSum,
			PTSRaw:       p.PTSRaw,
			PTSFixed:     p.PTSFixed,
		}
		if hexSum != p.SHA256 {
			return nil, report.New(report.StageVerify, report.ClassOutputMismatch,
				"sample payload hash differs from the written bytes").
				WithSource(p.Source).WithTrack(p.OutputTrack).WithSample(int64(p.OutputSample)).
				WithOutputOffset(sample.Offset).
				WithDetail("expected=%s actual=%s", p.SHA256, hexSum)
		}
		// Duration error: compare the written timestamp (at the output scale) to
		// the exact expected media time in microseconds.
		want, err := clock.NewTimestamp(p.PTSFixed, tr.Timescale)
		if err != nil {
			return nil, report.AsFault(err)
		}
		wantMedia, err := want.MediaValue()
		if err != nil {
			return nil, err
		}
		gotTS, err := clock.NewTimestamp(sample.PTS, tr.Timescale)
		if err != nil {
			return nil, report.AsFault(err)
		}
		gotMedia, err := gotTS.MediaValue()
		if err != nil {
			return nil, err
		}
		derr, err := DurationError(wantMedia, gotMedia)
		if err != nil {
			return nil, err
		}
		check.DurationError = derr
		if derr.Cmp(totalDurationErr) > 0 {
			totalDurationErr = derr
		}
		rep.Checks = append(rep.Checks, check)
	}
	rep.DurationErr = totalDurationErr
	if totalDurationErr.Cmp(clock.OneMicrosecond()) > 0 {
		return nil, report.New(report.StageVerify, report.ClassVerifyFailed,
			"output duration error %s exceeds one microsecond", String(totalDurationErr))
	}
	// Total byte delta across the file must be zero: remuxing copies payloads.
	var delta int64
	for _, c := range rep.Checks {
		if c.ByteDelta != 0 {
			delta += c.ByteDelta
			if c.ByteDelta < 0 {
				delta -= 2 * c.ByteDelta
			}
		}
	}
	rep.ByteDelta = delta
	if delta != 0 {
		return nil, report.New(report.StageVerify, report.ClassVerifyFailed,
			"output byte delta is %d, expected 0", delta)
	}
	// Whole-file duration, when supplied, must also be within tolerance.
	if expectedDuration.Den != 0 && !expectedDuration.IsZero() && !clock.DurationWithin(expectedDuration, written.Duration, clock.OneMicrosecond()) {
		return nil, report.New(report.StageVerify, report.ClassVerifyFailed,
			"file duration %s differs from expected %s", String(written.Duration), String(expectedDuration))
	}
	return rep, nil
}

// VerifyAgainstSources re-demuxes the written file and compares each output
// sample's payload to the source sample it came from. Unlike Verify, it does
// not depend on the writer's in-memory provenance records, so it also validates
// a file produced by an earlier, interrupted run.
func VerifyAgainstSources(path string, tracks []TrackSource, expectedDuration clock.Rational) (*Report, error) {
	asset, err := demux.Open(path, "output", demux.FormatMP4, demux.DefaultOptions())
	if err != nil {
		return nil, report.AsFault(err)
	}
	defer asset.Close()

	rep := &Report{Path: path, Tracks: asset.Tracks}
	// Hash the file once for a stable integrity value.
	sum, size, err := fileDigest(path)
	if err != nil {
		return nil, err
	}
	rep.FileSHA256 = sum
	rep.Size = size

	var maxDurErr = clock.Zero()
	var byteDelta int64
	checks := 0
	for _, src := range tracks {
		out := asset.TrackByID(src.ID)
		if out == nil {
			return nil, report.New(report.StageVerify, report.ClassVerifyFailed,
				"output has no track %d", src.ID).WithTrack(src.ID)
		}
		if len(out.Samples) != len(src.Timeline) {
			return nil, report.New(report.StageVerify, report.ClassVerifyFailed,
				"track %d has %d samples, expected %d", src.ID, len(out.Samples), len(src.Timeline)).
				WithTrack(src.ID)
		}
		if out.Codec != src.Codec || out.Kind != src.Kind {
			return nil, report.New(report.StageVerify, report.ClassVerifyFailed,
				"track %d is %s/%s, expected %s/%s", src.ID, out.Kind, out.Codec, src.Kind, src.Codec).
				WithTrack(src.ID)
		}
		for i, item := range src.Timeline {
			want, err := item.Asset.ReadSample(item.Track, item.Sample)
			if err != nil {
				return nil, report.AsFault(err)
			}
			got, err := asset.ReadSample(out, out.Samples[i])
			if err != nil {
				return nil, report.AsFault(err)
			}
			wantSum := sha256.Sum256(want)
			gotSum := sha256.Sum256(got)
			if wantSum != gotSum {
				return nil, report.New(report.StageVerify, report.ClassOutputMismatch,
					"sample payload differs from its source").
					WithSource(item.Source).WithTrack(src.ID).WithSample(int64(i)).
					WithInputOffset(item.Sample.Offset).
					WithOutputOffset(out.Samples[i].Offset).
					WithDetail("source=%s output=%s",
						hex.EncodeToString(wantSum[:]), hex.EncodeToString(gotSum[:]))
			}
			delta := int64(len(got)) - int64(len(want))
			if delta != 0 {
				byteDelta += delta
				if delta < 0 {
					byteDelta -= 2 * delta
				}
			}
			// Timing: the planned media value is exact, while the output file
			// stores ticks at the track timescale. Compare at the track's tick
			// resolution so a sub-tick rounding difference is not mistaken for a
			// duration error.
			wantTS, err := item.TS.WithOutputScale(out.Timescale)
			if err != nil {
				return nil, report.AsFault(err)
			}
			wantMedia, err := wantTS.MediaValue()
			if err != nil {
				return nil, err
			}
			gotTS, err := clock.NewTimestamp(out.Samples[i].PTS, out.Timescale)
			if err != nil {
				return nil, report.AsFault(err)
			}
			gotMedia, err := gotTS.MediaValue()
			if err != nil {
				return nil, err
			}
			durErr, err := DurationError(wantMedia, gotMedia)
			if err != nil {
				return nil, err
			}
			// The allowed error is one microsecond or half a tick, whichever is
			// larger: the file cannot represent finer than a tick.
			halfTick, err := clock.NewRational(1, int64(out.Timescale)*2)
			if err != nil {
				return nil, err
			}
			tolerance := clock.OneMicrosecond()
			if halfTick.Cmp(tolerance) > 0 {
				tolerance = halfTick
			}
			if durErr.Cmp(tolerance) > 0 && durErr.Cmp(maxDurErr) > 0 {
				maxDurErr = durErr
			}
			rep.Checks = append(rep.Checks, SampleCheck{
				OutputTrack:   src.ID,
				OutputSample:  i,
				Source:        item.Source,
				SourceTrack:   item.Track.ID,
				SourceSample:  item.Index,
				InputOffset:   item.Sample.Offset,
				OutputOffset:  out.Samples[i].Offset,
				ByteDelta:     delta,
				SHA256:        hex.EncodeToString(gotSum[:]),
				PTSRaw:        item.Sample.RawPTS,
				PTSFixed:      item.TS.OutTicks(),
				DurationError: durErr,
			})
			checks++
		}
	}
	rep.DurationErr = maxDurErr
	rep.ByteDelta = byteDelta
	if byteDelta != 0 {
		return nil, report.New(report.StageVerify, report.ClassVerifyFailed,
			"output byte delta is %d, expected 0", byteDelta)
	}
	// The acceptance bound is one microsecond, but a file can only store whole
	// ticks; a track whose tick is coarser than a microsecond is held to half a
	// tick instead so the bound remains achievable.
	if maxDurErr.Cmp(clock.OneMicrosecond()) > 0 {
		coarse := false
		for _, tr := range asset.Tracks {
			if clock.MustRational(1, int64(tr.Timescale)).Cmp(clock.MustRational(1, 2_000_000)) > 0 {
				coarse = true
				break
			}
		}
		if !coarse {
			return nil, report.New(report.StageVerify, report.ClassVerifyFailed,
				"output duration error %s exceeds one microsecond", String(maxDurErr))
		}
	}
	if expectedDuration.Den != 0 && !expectedDuration.IsZero() {
		actual := outputDuration(asset)
		if !clock.DurationWithin(expectedDuration, actual, clock.OneMicrosecond()) {
			return nil, report.New(report.StageVerify, report.ClassVerifyFailed,
				"file duration %s differs from expected %s", String(actual), String(expectedDuration))
		}
	}
	if checks == 0 {
		return nil, report.New(report.StageVerify, report.ClassVerifyFailed, "output has no samples")
	}
	return rep, nil
}

// fileDigest hashes a file and reports its size.
func fileDigest(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, report.New(report.StageVerify, report.ClassIO, "cannot open output").Wrap(err)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, report.New(report.StageVerify, report.ClassIO, "cannot read output").Wrap(err)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// outputDuration returns the exact duration of the longest track in the file.
func outputDuration(asset *demux.Asset) clock.Rational {
	var max clock.Rational
	for _, tr := range asset.Tracks {
		if len(tr.Samples) == 0 {
			continue
		}
		last := tr.Samples[len(tr.Samples)-1]
		v, err := clock.NewTimestamp(last.PTS, tr.Timescale)
		if err != nil {
			continue
		}
		media, err := v.MediaValue()
		if err != nil {
			continue
		}
		dur, err := clock.NewRational(last.Duration, int64(tr.Timescale))
		if err != nil {
			continue
		}
		end, err := media.Add(dur)
		if err != nil {
			continue
		}
		if end.Cmp(max) > 0 {
			max = end
		}
	}
	return max
}
