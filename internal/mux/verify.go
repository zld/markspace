package mux

import (
	"crypto/sha256"
	"encoding/hex"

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
	Tracks        []demux.Track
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
