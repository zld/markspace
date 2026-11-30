package runner

import (
	"context"
	"os"

	"archive-lab/internal/manifest"
	"archive-lab/internal/manifest/scan"
	"archive-lab/internal/media"
	"archive-lab/internal/media/quality"
)

// Streamer processes an indexed playlist one segment at a time, persisting
// progress after every segment so a rerun resumes from the valid boundary.
type Streamer struct {
	cache  *Cache
	limits scan.Limits
}

// NewStreamer wires a streamer to its cache and scan limits.
func NewStreamer(cache *Cache, limits scan.Limits) *Streamer {
	return &Streamer{cache: cache, limits: limits}
}

// Run executes the plan. A completed cache entry is returned as a hit;
// otherwise processing starts (or resumes) and streams every adopted
// segment. Damaged input aborts with a locatable error naming the stage,
// segment ordinal and byte offset. rebuilt records whether the scan rebuilt
// the input index for this invocation.
func (s *Streamer) Run(ctx context.Context, idx *scan.Index, cfg *quality.Config, rebuilt bool) (*Report, bool, error) {
	if len(idx.Playlist.Representations) == 0 {
		return nil, false, media.Locate("run", media.Location{},
			media.ErrInvalidDuration, "index contains no representation")
	}
	rep := idx.Playlist.Representations[0]
	key := Key(idx.InputDigest, cfg.Digest())

	if entry := s.cache.Load(key); entry != nil && entry.Status == StatusComplete &&
		entry.Report != nil {
		entry.Report.IndexRebuilt = rebuilt
		entry.Report.CacheState = StatusHit
		return entry.Report, true, nil
	}
	entry := s.cache.Load(key)
	if entry == nil {
		entry = &Entry{Key: key, InputDigest: idx.InputDigest,
			ConfigDigest: cfg.Digest(), Status: StatusRunning}
	}
	done := map[int]bool{}
	for _, seq := range entry.Completed {
		done[seq] = true
	}

	records := map[string]scan.FileInfo{}
	for _, f := range idx.Files {
		records[f.Path] = f
	}
	timeline, err := media.NewTimeline(rep.Timescale)
	if err != nil {
		return nil, false, media.Locate("run", rep.Loc, err, "timeline init")
	}

	for _, seg := range rep.Segments {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if done[seg.Seq] {
			if _, err := timeline.Add(int64(seg.Seq), seg.RawDuration); err != nil {
				return nil, false, media.Locate("run", seg.Loc, err, "resume timeline")
			}
			continue
		}
		res, err := s.processSegment(seg, rep.Timescale, records, timeline, cfg)
		if err != nil {
			entry.Status = StatusFailed
			entry.FailedSegment = seg.Seq + 1
			if le, ok := media.AsLocatable(err); ok {
				entry.FailedStage = le.Op
			} else {
				entry.FailedStage = "process"
			}
			_ = s.cache.Save(entry)
			return nil, false, err
		}
		entry.Segments = append(entry.Segments, res)
		entry.Completed = append(entry.Completed, seg.Seq)
		if err := s.cache.Save(entry); err != nil {
			return nil, false, err
		}
	}

	if timeline.DriftNanos() > media.MaxTimelineDriftNanos {
		return nil, false, media.Locate("run", rep.Loc, media.ErrTimelineDrift,
			"playlist timeline drift exceeds 1ms")
	}
	report := buildReport(idx, cfg, entry, timeline)
	report.IndexRebuilt = rebuilt
	entry.Status = StatusComplete
	entry.Report = report
	if err := s.cache.Save(entry); err != nil {
		return nil, false, err
	}
	return report, false, nil
}

func (s *Streamer) processSegment(seg manifest.Segment, timescale uint32,
	records map[string]scan.FileInfo, timeline *media.Timeline,
	cfg *quality.Config) (SegmentResult, error) {
	// Stage read: stream-hash the segment and verify bytes against the index.
	rec, known := records[seg.URI]
	if !known {
		return SegmentResult{}, media.Locate("read", seg.Loc,
			media.ErrInvalidDuration, "segment absent from scan index")
	}
	info, err := scan.HashFile(seg.URI, s.limits.MaxSegmentBytes)
	if err != nil {
		return SegmentResult{}, err
	}
	if info.Size != rec.Size || info.SHA256 != rec.SHA256 {
		return SegmentResult{}, media.Locate("read",
			media.Location{Path: seg.URI, ByteOffset: info.Size, SegmentSeq: seg.Seq},
			media.ErrInvalidDuration, "segment digest changed since scan")
	}

	// Stage time: validate duration and fold it into the shared timeline.
	if _, err := timeline.Add(int64(seg.Seq), seg.RawDuration); err != nil {
		return SegmentResult{}, media.Locate("time", seg.Loc, err, "segment time merge")
	}

	// Stage measure: objective quality from real fMP4 samples. Any parse
	// failure (truncation or absent mdat) aborts the run with a location
	// that names the file, segment ordinal and current byte offset.
	psnr, _, samples, mErr := quality.Measure(seg.URI, cfg.ChosenBps, seg.DurationNanos)
	if mErr != nil {
		loc := media.Location{Path: seg.URI, SegmentSeq: seg.Seq + 1}
		if st, statErr := os.Stat(seg.URI); statErr == nil {
			loc.ByteOffset = st.Size()
		}
		return SegmentResult{}, media.Locate("measure", loc, mErr, "mp4 parse failed")
	}
	res := SegmentResult{
		Seq: seg.Seq, BytesVerified: info.Size, DurationNanos: seg.DurationNanos,
		Samples: samples, PSNRDB: psnr, PSNRAvailable: true,
	}
	// Deterministic output size derived solely from chosen rate and duration.
	res.OutputBytes = cfg.ChosenBps * seg.DurationNanos / (8 * media.NanoPerSecond)
	return res, nil
}
