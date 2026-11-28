package mux

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"

	"mediacross/internal/clock"
	"mediacross/internal/demux"
	"mediacross/internal/report"
)

// validateTracks refuses inputs the writer cannot represent losslessly.
func validateTracks(tracks []TrackSource) error {
	seen := map[uint32]bool{}
	for _, tr := range tracks {
		if tr.ID == 0 {
			return report.New(report.StageMux, report.ClassSampleTable, "output track id 0 is invalid")
		}
		if seen[tr.ID] {
			return report.New(report.StageMux, report.ClassSampleTable,
				"duplicate output track id %d", tr.ID).WithTrack(tr.ID)
		}
		seen[tr.ID] = true
		if tr.Timescale == 0 {
			return report.New(report.StageMux, report.ClassInvalidTimestamp,
				"output timescale is zero").WithTrack(tr.ID)
		}
		if len(tr.SampleEntry) < 8 {
			return report.New(report.StageMux, report.ClassSampleTable,
				"sample entry is missing or truncated").WithTrack(tr.ID)
		}
		if tr.Kind != demux.KindVideo && tr.Kind != demux.KindAudio {
			return report.New(report.StageMux, report.ClassUnsupportedCodec,
				"output track %d has unsupported kind %q", tr.ID, tr.Kind).WithTrack(tr.ID)
		}
		if _, ok := demux.LookupCodec(tr.Codec); !ok {
			return report.New(report.StageMux, report.ClassUnsupportedCodec,
				"codec %q is not in the lossless remux allowlist", tr.Codec).WithTrack(tr.ID)
		}
		if len(tr.Timeline) == 0 {
			return report.New(report.StageMux, report.ClassMissingTrack,
				"output track %d has no samples", tr.ID).WithTrack(tr.ID)
		}
		for i, item := range tr.Timeline {
			if item.Sample.Size <= 0 {
				return report.New(report.StageMux, report.ClassSampleTable,
					"sample %d has non-positive size %d", i, item.Sample.Size).
					WithTrack(tr.ID).WithSample(int64(i))
			}
			if item.Sample.Size > int64(^uint32(0)) {
				return report.New(report.StageMux, report.ClassSampleTooLarge,
					"sample %d is %d bytes", i, item.Sample.Size).
					WithTrack(tr.ID).WithSample(int64(i))
			}
			if item.Sample.Duration < 0 {
				return report.New(report.StageMux, report.ClassInvalidTimestamp,
					"sample %d has negative duration", i).WithTrack(tr.ID).WithSample(int64(i))
			}
		}
	}
	return nil
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// seekerSHA256 hashes exactly size bytes from the start of r.
func seekerSHA256(r io.ReadSeeker, size int64) (string, error) {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return "", report.New(report.StageMux, report.ClassIO, "cannot rewind output for hashing").Wrap(err)
	}
	h := sha256.New()
	if _, err := io.CopyN(h, r, size); err != nil {
		return "", report.New(report.StageMux, report.ClassIO, "cannot hash output").Wrap(err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// DurationError returns |expected-actual| exactly; helpers below render it.
func DurationError(expected, actual clock.Rational) (clock.Rational, error) {
	d, err := expected.Sub(actual)
	if err != nil {
		return clock.Rational{}, report.New(report.StageVerify, report.ClassInternal,
			"cannot compare durations: %v", err)
	}
	if d.Sign() < 0 {
		d = d.Neg()
	}
	return d, nil
}

// String renders a duration error compactly for diagnostics.
func String(r clock.Rational) string { return fmt.Sprintf("%d/%d s", r.Num, r.Den) }
