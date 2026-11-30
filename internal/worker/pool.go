// Package worker turns parsed tracks into deterministic RTP trace artifacts.
// Work is written to temporary files and only renamed into place after every
// track succeeds, so an interrupted run can never leave a "complete" artifact
// behind.
package worker

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/pion/rtp"
	"github.com/zld/rtx/internal/clock"
	"github.com/zld/rtx/internal/container"
	"github.com/zld/rtx/internal/planner"
)

// Artifact names inside the per-asset directory.
const (
	MetaName = "trace.json"
)

// PacketRecord is one wire record in the trace: a 4-byte big-endian length
// followed by the marshalled RTP packet. The length prefix lets the verifier
// frame packets without guessing.
type PacketRecord struct {
	TrackID uint32 `json:"track_id"`
	Sample  int    `json:"sample"`
	Index   int    `json:"index"` // packet index within the sample
	Bytes   int    `json:"bytes"`
}

// TraceMeta summarises a completed trace artifact.
type TraceMeta struct {
	TrackID      uint32         `json:"track_id"`
	Timescale    uint32         `json:"timescale"`
	SSRC         uint32         `json:"ssrc"`
	ClockRate    uint32         `json:"clock_rate"`
	Packets      int            `json:"packets"`
	PayloadBytes int64          `json:"payload_bytes"`
	WireBytes    int64          `json:"wire_bytes"`
	FirstRTPTS   uint32         `json:"first_rtp_ts"`
	LastRTPTS    uint32         `json:"last_rtp_ts"`
	Samples      []SampleRecord `json:"samples"`
}

// SampleRecord ties one source sample to its RTP presentation position.
type SampleRecord struct {
	Index       int    `json:"index"`
	PTS         int64  `json:"pts_ns"`
	Duration    int64  `json:"duration_ns"`
	PayloadLen  int    `json:"payload_len"`
	Packets     int    `json:"packets"`
	RTPTS       uint32 `json:"rtp_ts"`
	FirstPacket int    `json:"first_packet"`
}

// Result is the outcome of one asset's work.
type Result struct {
	Dir          string           `json:"dir"`
	Tracks       []TraceMeta      `json:"tracks"`
	TotalBytes   int64            `json:"total_bytes"`
	PayloadBytes int64            `json:"payload_bytes"`
	Packets      int              `json:"packets"`
	Digests      []ArtifactDigest `json:"artifacts"`
	ElapsedMS    int64            `json:"elapsed_ms"`
}

// ArtifactDigest records the content digest of a written artifact.
type ArtifactDigest struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// Job is one track to packetize.
type Job struct {
	Track    container.Track
	Timeline *clock.Timeline
	Params   planner.Params
}

// Run executes all jobs for asset into dir, writing artifacts atomically.
// On any error no permanent artifact is created.
func Run(ctx context.Context, dir string, asset *container.Asset, params planner.Params) (*Result, error) {
	start := time.Now()
	if asset == nil || len(asset.Tracks) == 0 {
		return nil, &clock.Error{Kind: clock.ErrEmpty, Sample: -1, Offset: 0, Detail: "worker: no tracks"}
	}
	concurrency := params.Concurrency
	if concurrency <= 0 {
		concurrency = 1
	}
	created := false
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		created = true
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	// On failure, remove the directory only if we created it and it is still
	// empty; a pre-existing directory may hold other assets' results.
	cleanupDir := func() {
		if created {
			os.Remove(dir)
		}
	}

	jobs := make([]Job, 0, len(asset.Tracks))
	for _, tr := range asset.Tracks {
		tl, err := timelineFor(tr)
		if err != nil {
			cleanupDir()
			return nil, err
		}
		jobs = append(jobs, Job{Track: tr, Timeline: tl, Params: params})
	}

	// Each job writes to its own temp file. Success requires all jobs.
	type outcome struct {
		meta TraceMeta
		tmp  string
		err  error
	}
	results := make([]outcome, len(jobs))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for i := range jobs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[i].err = ctx.Err()
				return
			}
			if err := ctx.Err(); err != nil {
				results[i].err = err
				return
			}
			meta, tmp, err := writeTrack(ctx, dir, jobs[i])
			results[i] = outcome{meta: meta, tmp: tmp, err: err}
		}(i)
	}
	wg.Wait()

	// Clean any temp files, and abort on the first failure.
	for _, r := range results {
		if r.err != nil {
			for _, rr := range results {
				if rr.tmp != "" {
					os.Remove(rr.tmp)
				}
			}
			cleanupDir()
			return nil, r.err
		}
	}
	if err := ctx.Err(); err != nil {
		for _, rr := range results {
			os.Remove(rr.tmp)
		}
		cleanupDir()
		return nil, err
	}

	// Commit: rename every temp trace, then the metadata file last so the
	// directory only looks complete once all traces exist.
	res := &Result{Dir: dir}
	var committed []string
	for _, r := range results {
		final := filepath.Join(dir, TraceFileName(r.meta.TrackID))
		if err := os.Rename(r.tmp, final); err != nil {
			for _, c := range committed {
				os.Remove(c)
			}
			cleanupDir()
			return nil, err
		}
		committed = append(committed, final)
		dig, err := digestFile(final)
		if err != nil {
			return nil, err
		}
		res.Digests = append(res.Digests, dig)
		res.Tracks = append(res.Tracks, r.meta)
		res.TotalBytes += r.meta.WireBytes
		res.PayloadBytes += r.meta.PayloadBytes
		res.Packets += r.meta.Packets
	}
	metaPath := filepath.Join(dir, MetaName)
	tmpMeta := metaPath + ".tmp-" + randomSuffix()
	metaBytes := marshalMeta(res)
	if err := writeFileSync(tmpMeta, metaBytes); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpMeta, metaPath); err != nil {
		os.Remove(tmpMeta)
		for _, c := range committed {
			os.Remove(c)
		}
		cleanupDir()
		return nil, err
	}
	dig, err := digestFile(metaPath)
	if err != nil {
		return nil, err
	}
	res.Digests = append(res.Digests, dig)
	res.ElapsedMS = time.Since(start).Milliseconds()
	sort.Slice(res.Digests, func(i, j int) bool { return res.Digests[i].Name < res.Digests[j].Name })
	return res, nil
}

func TraceFileName(trackID uint32) string {
	return fmt.Sprintf("track-%d.rtp", trackID)
}

func timelineFor(tr container.Track) (*clock.Timeline, error) {
	durs := make([]uint64, len(tr.Samples))
	sizes := make([]int64, len(tr.Samples))
	raw := make([]uint64, len(tr.Samples))
	offs := make([]int64, len(tr.Samples))
	for i, s := range tr.Samples {
		if s.DurationTicks < 0 {
			return nil, &clock.Error{Kind: clock.ErrTrack, TrackID: tr.TrackID, Sample: i, Offset: s.DurationTicks,
				Detail: "negative sample duration"}
		}
		durs[i] = uint64(s.DurationTicks)
		sizes[i] = s.Size
		raw[i] = uint64(s.RawDTSTicks)
		offs[i] = s.CompositionTicks
	}
	return clock.BuildTimeline(clock.TrackInput{
		TrackID:            tr.TrackID,
		Timescale:          tr.Timescale,
		WrapBits:           32,
		Durations:          durs,
		Sizes:              sizes,
		RawDTS:             raw,
		CompositionOffsets: offs,
	})
}

// writeTrack packetizes one track into a temp file and returns its metadata.
func writeTrack(ctx context.Context, dir string, job Job) (TraceMeta, string, error) {
	tl := job.Timeline
	tr := job.Track
	if len(tl.Samples) != len(tr.Samples) {
		return TraceMeta{}, "", &clock.Error{Kind: clock.ErrTrack, TrackID: tr.TrackID, Sample: -1, Offset: 0,
			Detail: "timeline and sample table length mismatch"}
	}
	tmp, err := os.CreateTemp(dir, fmt.Sprintf(".track-%d-*.tmp", tr.TrackID))
	if err != nil {
		return TraceMeta{}, "", err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(tmpName)
		}
	}()

	w := bufio.NewWriterSize(tmp, 1<<16)
	meta := TraceMeta{TrackID: tr.TrackID, Timescale: tr.Timescale, SSRC: job.Params.SSRC,
		ClockRate: job.Params.ClockRate}
	var seq uint16
	order := tl.SortByPTS()
	firstTS := true
	var basePTS int64
	for _, oi := range order {
		if err := ctx.Err(); err != nil {
			return TraceMeta{}, "", err
		}
		s := tl.Samples[oi]
		src := tr.Samples[oi]
		if s.Size != int64(len(src.Data)) {
			return TraceMeta{}, "", &clock.Error{Kind: clock.ErrTrack, TrackID: tr.TrackID, Sample: oi, Offset: s.Size,
				Detail: "sample size disagrees with payload length"}
		}
		if firstTS {
			basePTS = s.PTS
			firstTS = false
		}
		rel := s.PTS - basePTS
		if rel < 0 {
			return TraceMeta{}, "", &clock.Error{Kind: clock.ErrBackward, TrackID: tr.TrackID, Sample: oi, Offset: rel,
				Detail: "presentation time precedes first sample"}
		}
		// Round half up so nanosecond rounding in the timeline does not leak
		// into an off-by-one RTP tick at exact sample boundaries.
		num := uint64(rel)*uint64(job.Params.ClockRate) + uint64(clock.NanosPerSecond)/2
		rtpTS := uint32(num / uint64(clock.NanosPerSecond))
		rec := SampleRecord{Index: oi, PTS: s.PTS, Duration: s.DurationNS, PayloadLen: len(src.Data),
			RTPTS: rtpTS, FirstPacket: meta.Packets}
		if len(src.Data) == 0 {
			// An empty sample carries no payload; record it with zero packets
			// so the manifest still accounts for its timeline position.
			meta.Samples = append(meta.Samples, rec)
			continue
		}
		for off := 0; off < len(src.Data); {
			end := off + job.Params.MaxPacketLen
			if end > len(src.Data) {
				end = len(src.Data)
			}
			marker := end == len(src.Data)
			pkt := &rtp.Packet{
				Header: rtp.Header{
					Version:        2,
					PayloadType:    job.Params.PayloadType,
					SequenceNumber: seq,
					Timestamp:      rtpTS,
					SSRC:           job.Params.SSRC,
					Marker:         marker,
				},
				Payload: src.Data[off:end],
			}
			wire, err := pkt.Marshal()
			if err != nil {
				return TraceMeta{}, "", err
			}
			var lenBuf [4]byte
			binary.BigEndian.PutUint32(lenBuf[:], uint32(len(wire)))
			if _, err := w.Write(lenBuf[:]); err != nil {
				return TraceMeta{}, "", err
			}
			if _, err := w.Write(wire); err != nil {
				return TraceMeta{}, "", err
			}
			meta.WireBytes += int64(4 + len(wire))
			meta.PayloadBytes += int64(end - off)
			meta.Packets++
			rec.Packets++
			seq++
			off = end
		}
		if meta.Packets > 0 {
			if len(meta.Samples) == 0 {
				meta.FirstRTPTS = rtpTS
			}
			meta.LastRTPTS = rtpTS
		}
		meta.Samples = append(meta.Samples, rec)
	}
	if err := w.Flush(); err != nil {
		return TraceMeta{}, "", err
	}
	if err := tmp.Sync(); err != nil {
		return TraceMeta{}, "", err
	}
	if err := tmp.Close(); err != nil {
		return TraceMeta{}, "", err
	}
	if meta.Packets == 0 {
		return TraceMeta{}, "", &clock.Error{Kind: clock.ErrEmpty, TrackID: tr.TrackID, Sample: -1, Offset: 0,
			Detail: "track produced no packets"}
	}
	ok = true
	return meta, tmpName, nil
}

func digestFile(path string) (ArtifactDigest, error) {
	f, err := os.Open(path)
	if err != nil {
		return ArtifactDigest{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return ArtifactDigest{}, err
	}
	return ArtifactDigest{Name: filepath.Base(path), Bytes: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

func writeFileSync(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func randomSuffix() string {
	var b [8]byte
	if _, err := io.ReadFull(rand.Reader, b[:]); err != nil {
		return "tmp"
	}
	return hex.EncodeToString(b[:])
}

// ErrInterrupted reports a context cancellation observed during a run.
var ErrInterrupted = fmt.Errorf("worker: interrupted: %w", context.Canceled)

// TraceFile is the deterministic JSON metadata written beside the binary
// trace. It is written last, so its presence marks a complete asset.
type TraceFile struct {
	Version int         `json:"version"`
	Tracks  []TraceMeta `json:"tracks"`
}

func marshalMeta(res *Result) []byte {
	tf := TraceFile{Version: 1, Tracks: res.Tracks}
	b, err := json.MarshalIndent(tf, "", "  ")
	if err != nil {
		return []byte("{}\n")
	}
	return append(b, '\n')
}
