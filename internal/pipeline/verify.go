package pipeline

import (
	"bytes"

	"mediarc/internal/demux"
	"mediarc/internal/media"
	"mediarc/internal/report"
	"mediarc/internal/timeline"
)

// Verify reconciles a remuxed output against its source container and mapping.
// It re-parses the output and checks every sample's bytes, duration and order,
// returning a manifest with exact per-item deltas. Any disagreement is a
// verify-stage failure; the caller must not emit a success manifest on error.
func Verify(src *demux.Container, mapping *timeline.Mapping, outputPath string,
	inputSHA, outputSHA string) (*report.Manifest, error) {
	out, err := demux.ParseMP4(outputPath)
	if err != nil {
		return nil, annotateVerify(err)
	}

	man := &report.Manifest{
		SourceFile:   src.Path,
		OutputFile:   outputPath,
		MovieScale:   src.MovieScale,
		InputSHA256:  inputSHA,
		OutputSHA256: outputSHA,
	}
	for _, tr := range src.Tracks {
		man.Tracks = append(man.Tracks, report.TrackSummary{
			TrackID: tr.TrackID, Kind: string(tr.Kind), CodecType: tr.CodecType,
			SampleCount: len(tr.Samples), Timescale: tr.Timescale,
		})
	}

	outByTrack := map[uint32]*demux.Track{}
	for _, tr := range out.Tracks {
		outByTrack[tr.TrackID] = tr
	}

	// Verify against the mapping items, which already carry provenance.
	for _, it := range mapping.Items {
		// Source provenance must point at a valid half-open range inside the
		// source container's media data. A tampered/invalid offset fails here
		// at the verify stage rather than being silently accepted.
		if it.SrcRange.Start < 0 || it.SrcRange.End <= it.SrcRange.Start ||
			!src.MdatRange.Contains(it.SrcRange.Start) ||
			it.SrcRange.End > src.MdatRange.End {
			return nil, media.NewErrorAt(media.StageVerify, media.CodeBadOffset,
				it.TargetTrack, it.SrcRange.Start,
				"mapped item source offset outside source mdat")
		}
		dst, ok := outByTrack[it.TargetTrack]
		if !ok {
			return nil, media.NewErrorAt(media.StageVerify, media.CodeDigestMismatch,
				it.TargetTrack, it.SrcRange.Start, "output missing mapped track")
		}
		if int(it.SourceSample) >= len(dst.Samples) {
			return nil, media.NewErrorAt(media.StageVerify, media.CodeDigestMismatch,
				it.TargetTrack, it.SrcRange.Start, "output missing mapped sample")
		}
		dstSample := dst.Samples[it.SourceSample]

		// Byte delta: difference in payload length plus any content change.
		byteDelta := int64(len(dstSample.Payload)) - int64(len(it.Payload))
		if !bytes.Equal(dstSample.Payload, it.Payload) {
			return nil, media.NewErrorAt(media.StageVerify, media.CodeDigestMismatch,
				it.TargetTrack, it.SrcRange.Start,
				"sample payload bytes differ from source")
		}
		// Time delta: duration must be preserved exactly.
		timeDelta := int64(dstSample.Duration) - it.Duration
		if timeDelta != 0 {
			return nil, media.NewErrorAt(media.StageVerify, media.CodeDigestMismatch,
				it.TargetTrack, it.SrcRange.Start, "sample duration differs from source")
		}
		if dstSample.Sync != it.Sync {
			return nil, media.NewErrorAt(media.StageVerify, media.CodeDigestMismatch,
				it.TargetTrack, it.SrcRange.Start, "sync flag differs from source")
		}

		man.AddItem(report.ItemRecord{
			SourceFile:        it.SourceFile,
			SourceTrack:       it.SourceTrack,
			SourceSampleStart: it.SourceSample,
			SourceSampleEnd:   it.SourceSample + 1,
			TargetTrack:       it.TargetTrack,
			TimeDeltaTicks:    timeDelta,
			ByteDelta:         byteDelta,
			SampleSHA256:      report.HashBytes(it.Payload),
		})
	}

	// Track counts must match end to end.
	if man.TotalSamples != src.SampleCount() || man.TotalSamples != out.SampleCount() {
		return nil, media.NewError(media.StageVerify, media.CodeDigestMismatch,
			"input/output sample count mismatch")
	}
	man.Digest()
	return man, nil
}

// annotateVerify promotes any parse error encountered while reading the output
// to the verify stage while preserving its offset.
func annotateVerify(err error) error {
	me := media.AsError(err)
	if me == nil {
		return media.Wrap(media.StageVerify, media.CodeDigestMismatch, 0, -1, err)
	}
	return media.NewErrorAt(media.StageVerify, me.Code, me.TrackID, me.Offset, me.Detail)
}
