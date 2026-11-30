package scenario

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"mediasync/internal/align"
	"mediasync/internal/cache"
	"mediasync/internal/clock"
	"mediasync/internal/fixture"
	"mediasync/internal/manifest"
	"mediasync/internal/mp4"
	"mediasync/internal/mserr"
	"mediasync/internal/pipeline"
	"mediasync/internal/rtp"
	"mediasync/internal/subtitle"
)

// run carries state through one scenario execution.
type run struct {
	opts Options
	res  *Result
	// errs collects diagnostics surfaced through Result.Errors.
	errs mserr.List
	// fatal is the scenario's terminal error, if any.
	fatal error
}

// driftShift and driftScale model a rendition clock that runs 2% fast and two
// ticks ahead; the aligner must correct it before cutting.
const (
	driftShift = int64(2)
	driftScale = int64(2000) // parts per 100000
)

// errf records and returns a structured error.
func (r *run) errf(code mserr.Code, op, format string, args ...interface{}) error {
	e := mserr.New(code, op, format, args...)
	r.errs.Add(e)
	return e
}

// fail records err as the terminal error and returns it.
func (r *run) fail(err error) error {
	if err == nil {
		return nil
	}
	if r.fatal == nil {
		r.fatal = err
	}
	r.errs.Add(err)
	return err
}

// finish moves collected diagnostics into the result.
func (r *run) finish() {
	r.res.Errors = joinErrors(r.errs.Err())
}

// writeSample writes data to out/name and returns its path.
func (r *run) writeSample(name string, data []byte) (string, error) {
	path := pathFor(r.opts.OutDir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", r.errf(mserr.CacheCorrupt, "scenario.write", "write %s: %v", name, err)
	}
	return path, nil
}

// videoFrames is the fixed sample length: 20 seconds at 30 fps.
const videoFrames = 600

// videoSpec builds a 20-second, 30 fps CFR video track spec.
func videoSpec(id uint32, keyEvery int) fixture.TrackSpec {
	return fixture.TrackSpec{
		ID: id, Kind: "video", Timescale: 90000, FrameDur: 3000,
		Frames: videoFrames, KeyEvery: keyEvery, SampleSize: 256, Width: 320, Height: 180,
	}
}

// vfrVideoSpec builds a 20-second video track with a mixed frame cadence so
// the scanner derives timing from the real per-sample durations.
func vfrVideoSpec(id uint32, keyEvery, offset int) fixture.TrackSpec {
	return fixture.TrackSpec{
		ID: id, Kind: "video", Timescale: 90000, FrameDur: 3000,
		Frames: videoFrames, KeyEvery: keyEvery, KeyOffset: offset,
		SampleSize: 256, Width: 320, Height: 180,
	}
}

// audioSpec builds a 20-second audio track spec (48 kHz, 1024-sample frames).
func audioSpec(id uint32) fixture.TrackSpec {
	return fixture.TrackSpec{
		ID: id, Kind: "audio", Timescale: 48000, FrameDur: 1024,
		Frames: 938, KeyEvery: 1, SampleSize: 128,
	}
}

// normal builds, scans and aligns a two-video, one-audio sample and commits a
// manifest. shift/scale drive a synthetic drift on rendition 1's timeline.
func (r *run) normal(shift, scale int64) error {
	return r.normalMedia(shift, scale, false)
}

// normalMedia builds the multi-rendition sample. vfr selects a variable frame
// cadence for both video renditions while keeping their keyframe grid shared.
func (r *run) normalMedia(shift, scale int64, vfr bool) error {
	var v1, v2 fixture.TrackSpec
	if vfr {
		v1, v2 = vfrVideoSpec(1, 30, 0), vfrVideoSpec(2, 30, 0)
	} else {
		v1, v2 = videoSpec(1, 30), videoSpec(2, 30)
	}
	specs := []fixture.TrackSpec{v1, v2, audioSpec(3)}
	var sources []manifest.Source
	tracks := make([]*mp4.Track, 0, len(specs))
	for i, spec := range specs {
		data, err := fixture.GenerateMP4(fixture.MP4Options{
			Tracks: []fixture.TrackSpec{spec}, Seed: r.opts.Seed + int64(i),
			StartWithMoov: true, VFR: vfr && spec.Kind == "video",
		})
		if err != nil {
			return r.fail(err)
		}
		name := fmt.Sprintf("%s-%d.mp4", spec.Kind, spec.ID)
		if _, err := r.writeSample(name, data); err != nil {
			return r.fail(err)
		}
		sources = append(sources, manifest.Source{
			Role: name, Name: spec.Kind + ":" + fmt.Sprint(spec.ID),
			Digest: fixture.Sha256Hex(data), Bytes: int64(len(data)),
		})
		tl, err := mp4.Scan(bytes.NewReader(data), clock.Canonical, mp4.DefaultLimits())
		if err != nil {
			return r.fail(err)
		}
		t := tl.Tracks[0]
		tracks = append(tracks, &t)
	}
	// Subtitles share the same canonical timebase as the media and are
	// recorded as a manifest source.
	srt := "1\n00:00:00,500 --> 00:00:02,000\nOpening line\n\n2\n00:00:03,000 --> 00:00:05,500\nSecond line\n"
	if _, err := r.writeSample("subs-en.srt", []byte(srt)); err != nil {
		return r.fail(err)
	}
	cues, err := subtitle.ParseSRT(clock.Canonical, strings.NewReader(srt), subtitle.DefaultLimits())
	if err != nil {
		return r.fail(err)
	}
	r.res.Cues = len(cues)
	sources = append(sources, manifest.Source{
		Role: "subs-en.srt", Name: "subs:en",
		Digest: fixture.Sha256Hex([]byte(srt)), Bytes: int64(len(srt)),
	})
	var videoRends []align.Rendition
	var drifts []manifest.Drift
	for i, tr := range tracks {
		if tr.Kind != mp4.KindVideo {
			continue
		}
		var model *clock.DriftModel
		if i == 1 && (shift != 0 || scale != 0) {
			tr, model = driftedTrack(tr, shift, scale)
		}
		rend, rep, err := align.RenditionFromTrack(tr, model)
		if err != nil {
			return r.fail(err)
		}
		videoRends = append(videoRends, rend)
		r.res.DriftTicks += rep.TotalAbsTicks
		if rep.Samples > 0 {
			drifts = append(drifts, manifest.Drift{Track: rep.Track, Scale: rep.Scale, TotalAbsTicks: rep.TotalAbsTicks})
		}
	}
	shared := align.SharedKeyframes(videoRends)
	if len(shared) < 2 {
		return r.fail(mserr.New(mserr.NoCommonKeyframe, "scenario.normal",
			"renditions share fewer than two keyframes"))
	}
	start := shared[0]
	end := shared[len(shared)-1]
	plan, err := align.BuildPlan(videoRends, start, end, align.DefaultLimits())
	if err != nil {
		return r.fail(err)
	}
	if err := r.verifySync(videoRends, plan); err != nil {
		return r.fail(err)
	}
	r.res.Segments = len(plan.Segments)
	if err := r.commit(sources, plan, drifts); err != nil {
		return r.fail(err)
	}
	return r.fatal
}

// driftedTrack returns a copy of tr whose composition times carry the
// synthetic source-clock drift, plus a model that maps those observed times
// back to the original values.
func driftedTrack(tr *mp4.Track, shift, scale int64) (*mp4.Track, *clock.DriftModel) {
	obs := &mp4.Track{ID: tr.ID, Kind: tr.Kind, Handler: tr.Handler, Timescale: tr.Timescale, Name: tr.Name}
	obs.Samples = make([]mp4.Sample, len(tr.Samples))
	for i, s := range tr.Samples {
		o := s.Composition
		s.Composition = o + o*scale/100000 + shift
		obs.Samples[i] = s
	}
	m := clock.NewDrift(clock.Canonical)
	samples := make([]clock.DriftSample, 0, 8)
	for i := 0; i < len(tr.Samples); i += 30 {
		samples = append(samples, clock.DriftSample{
			Source: obs.Samples[i].Composition,
			Ref:    tr.Samples[i].Composition,
		})
	}
	if len(samples) >= 2 {
		if err := m.Fit(samples); err != nil {
			m = nil
		}
	}
	return obs, m
}

// verifySync checks that every rendition boundary lands on a keyframe within
// one tick and records the largest disagreement.
func (r *run) verifySync(rends []align.Rendition, plan *align.Plan) error {
	var maxErr int64
	for _, seg := range plan.Segments {
		for _, rend := range rends {
			if d := nearestDistance(rend.Keyframes, seg.Start); d > maxErr {
				maxErr = d
			}
			if d := nearestDistance(rend.Keyframes, seg.End); d > maxErr {
				maxErr = d
			}
		}
	}
	r.res.SyncErrorTic = maxErr
	if maxErr > 1 {
		return mserr.New(mserr.NoCommonKeyframe, "scenario.sync",
			"rendition boundary disagrees by %d ticks", maxErr)
	}
	return nil
}

// nearestDistance returns the unsigned distance from v to the closest element
// of sorted, or -1 for an empty slice.
func nearestDistance(sorted []int64, v int64) int64 {
	if len(sorted) == 0 {
		return -1
	}
	best := int64(1<<62 - 1)
	for _, x := range sorted {
		d := x - v
		if d < 0 {
			d = -d
		}
		if d < best {
			best = d
		}
	}
	return best
}

// planFor returns the committed-segment view of a plan.
func planFor(p *align.Plan) []pipeline.CommittedSegment {
	out := make([]pipeline.CommittedSegment, len(p.Segments))
	for i, s := range p.Segments {
		out[i] = pipeline.CommittedSegment{Number: s.Number, Start: s.Start, End: s.End}
	}
	return out
}

// commit writes segment artifacts through the cache, advances the checkpoint
// after each verified segment, and writes the manifest. On resume it loads the
// checkpoint, re-verifies committed segments and rebuilds only the rest, so a
// resumed run never duplicates a segment or changes the manifest digest.
func (r *run) commit(sources []manifest.Source, plan *align.Plan, drifts []manifest.Drift) error {
	ck, err := pipeline.OpenCheckpoint(pathFor(r.opts.OutDir, "checkpoint.json"))
	if err != nil {
		return err
	}
	job := jobID(r.opts.Seed)
	committed := planFor(plan)
	planDigest := pipeline.PlanDigest(committed)
	var cp *pipeline.Checkpoint
	if r.opts.Resume {
		cp, err = ck.Load(job)
		if err != nil {
			return err
		}
	}
	if cp == nil {
		cp = &pipeline.Checkpoint{Job: job, PlanDigest: planDigest}
	}
	if cp.PlanDigest == "" {
		cp.PlanDigest = planDigest
	} else if cp.PlanDigest != planDigest {
		return mserr.New(mserr.CheckpointInvalid, "scenario.commit", "plan digest changed between runs")
	}
	state, err := pipeline.Resume(cp, committed)
	if err != nil {
		return err
	}
	store, err := cache.Open(pathFor(r.opts.OutDir, "cache"))
	if err != nil {
		return err
	}
	// Verify the committed prefix. A segment whose cached bytes no longer
	// match its recorded digest is cache pollution: the checkpoint is
	// truncated at that point and the segment is recomputed below, which
	// yields byte-identical data and therefore an unchanged manifest digest.
	reusable := 0
	for i := 0; i < state.Committed; i++ {
		prev := cp.Committed[i]
		_, res, verr := store.Get(prev.CacheKey)
		if verr != nil || !res.Hit {
			break
		}
		reusable++
	}
	if reusable < state.Committed {
		// Drop the polluted tail so Append rebuilds it in order.
		cp.Committed = cp.Committed[:reusable]
		r.res.CacheRepairs = state.Committed - reusable
		state = &pipeline.ResumeState{Committed: reusable, NextSegment: reusable + 1}
	}
	r.res.ResumedSegments = reusable
	// The first uncommitted segment (1-based) at which an injected
	// interruption stops the run.
	crashAt := -1
	if r.opts.CrashAfterSegments > 0 {
		crashAt = r.opts.CrashAfterSegments
	}
	rends := renditionNames(sources)
	segEntries := make([]manifest.Segment, 0, len(committed))
	newCommits := 0
	for i, cs := range committed {
		num := i + 1
		if num <= reusable {
			segEntries = append(segEntries, manifest.Segment{
				Number: num, Start: cs.Start, End: cs.End,
				Duration: cs.End - cs.Start, Renditions: rends,
			})
			continue
		}
		body := segmentBody(cs, rends)
		cacheKey := fmt.Sprintf("segment:%s:%d:%d-%d", job, num, cs.Start, cs.End)
		meta, err := store.Put(cacheKey, "segment", body)
		if err != nil {
			return err
		}
		cs.CacheKey = cacheKey
		cs.Digest = meta.Digest
		if err := cp.Append(cs); err != nil {
			return err
		}
		// Only advance the checkpoint after the segment content is durable.
		if err := ck.Save(cp); err != nil {
			return err
		}
		newCommits++
		if newCommits == crashAt {
			// Simulated interruption: the committed prefix is durable and
			// a resumed run will continue from it.
			return mserr.New(mserr.Internal, "scenario.commit",
				"simulated interruption after %d committed segments", newCommits)
		}
		segEntries = append(segEntries, manifest.Segment{
			Number: num, Start: cs.Start, End: cs.End,
			Duration: cs.End - cs.Start, Renditions: rends,
		})
	}
	doc, err := manifest.Build(clock.Canonical.TicksPerSecond, sources, segEntries, drifts, nil)
	if err != nil {
		return err
	}
	mb, err := doc.Bytes()
	if err != nil {
		return err
	}
	digest, err := doc.Digest()
	if err != nil {
		return err
	}
	if err := writeFileAtomic(pathFor(r.opts.OutDir, "manifest.json"), mb); err != nil {
		return err
	}
	cp.ManifestDigest = digest
	cp.Complete = true
	if err := ck.Save(cp); err != nil {
		return err
	}
	r.res.ManifestSHA256 = digest
	return nil
}

// jobID derives the stable job identity from the seed.
func jobID(seed int64) string { return fmt.Sprintf("mediasync-demo-seed-%d", seed) }

// renditionNames returns the video track names present in the sources.
func renditionNames(sources []manifest.Source) []string {
	var out []string
	for _, s := range sources {
		if strings.HasPrefix(s.Name, "video:") {
			out = append(out, s.Name)
		}
	}
	return out
}

// segmentBody builds the deterministic bytes stored for a segment: a canonical
// description the cache and checkpoint can address.
func segmentBody(cs pipeline.CommittedSegment, rends []string) []byte {
	return []byte(fmt.Sprintf("segment %d %d %d renditions=%s\n", cs.Number, cs.Start, cs.End, strings.Join(rends, ",")))
}

// pathFor joins a directory and a relative artifact name.
func pathFor(dir, name string) string { return filepath.Join(dir, name) }

// subdir returns dir/name.
func subdir(dir, name string) string { return filepath.Join(dir, name) }

// writeFileAtomic writes data to path through a temp file and rename.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".scenario-*.tmp")
	if err != nil {
		return mserr.New(mserr.CacheCorrupt, "scenario.write", "temp: %v", err)
	}
	name := tmp.Name()
	cleanup := func() { tmp.Close(); os.Remove(name) }
	if _, err := io.Copy(tmp, bytes.NewReader(data)); err != nil {
		cleanup()
		return mserr.New(mserr.CacheCorrupt, "scenario.write", "copy: %v", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return mserr.New(mserr.CacheCorrupt, "scenario.write", "sync: %v", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return mserr.New(mserr.CacheCorrupt, "scenario.write", "close: %v", err)
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return mserr.New(mserr.CacheCorrupt, "scenario.write", "rename: %v", err)
	}
	return nil
}

// noKeyframe builds two renditions whose keyframes never coincide inside the
// overlapping range and confirms the aligner refuses to cut.
func (r *run) noKeyframe() error {
	videoA := videoSpec(1, 30)
	videoB := videoSpec(2, 30)
	// Phase rendition 2's keyframes by half an interval: 0,30,60... vs
	// 15,45,75... never coincide.
	videoB.KeyOffset = 15
	specs := []fixture.TrackSpec{videoA, videoB}
	var rends []align.Rendition
	for i, spec := range specs {
		data, err := fixture.GenerateMP4(fixture.MP4Options{
			Tracks: []fixture.TrackSpec{spec}, Seed: r.opts.Seed + int64(i), StartWithMoov: true,
		})
		if err != nil {
			return r.fail(err)
		}
		if _, err := r.writeSample(fmt.Sprintf("video-%d.mp4", spec.ID), data); err != nil {
			return r.fail(err)
		}
		tl, err := mp4.Scan(bytes.NewReader(data), clock.Canonical, mp4.DefaultLimits())
		if err != nil {
			return r.fail(err)
		}
		rend, _, err := align.RenditionFromTrack(&tl.Tracks[0], nil)
		if err != nil {
			return r.fail(err)
		}
		rends = append(rends, rend)
	}
	end := rends[0].End
	if rends[1].End < end {
		end = rends[1].End
	}
	_, err := align.BuildPlan(rends, rends[0].Start, end, align.DefaultLimits())
	if err == nil {
		return r.fail(mserr.New(mserr.NoCommonKeyframe, "scenario.no_keyframe",
			"expected no shared boundary but found one"))
	}
	if !mserr.HasCode(err, mserr.NoCommonKeyframe) {
		return r.fail(err)
	}
	return r.fail(err)
}

// corrupt writes a truncated MP4 and confirms the scanner refuses it without
// producing a timeline.
func (r *run) corrupt() error {
	full, err := fixture.GenerateMP4(fixture.MP4Options{
		Tracks: []fixture.TrackSpec{videoSpec(1, 30)}, Seed: r.opts.Seed, StartWithMoov: true,
	})
	if err != nil {
		return r.fail(err)
	}
	cut := full[:len(full)-100]
	if _, err := r.writeSample("video-1-truncated.mp4", cut); err != nil {
		return r.fail(err)
	}
	tl, err := mp4.Scan(bytes.NewReader(cut), clock.Canonical, mp4.DefaultLimits())
	if err == nil {
		return r.fail(mserr.New(mserr.Internal, "scenario.corrupt",
			"truncated input unexpectedly scanned into %d tracks", len(tl.Tracks)))
	}
	if tl != nil {
		return r.fail(mserr.New(mserr.Internal, "scenario.corrupt", "truncated input produced a timeline"))
	}
	return r.fail(err)
}

// overlap writes a subtitle file with overlapping cues and confirms the parser
// refuses it with a located error.
func (r *run) overlap() error {
	srt := "1\n00:00:01,000 --> 00:00:04,000\nFirst line\n\n2\n00:00:03,500 --> 00:00:06,000\nOverlapping line\n"
	if _, err := r.writeSample("subs-en.srt", []byte(srt)); err != nil {
		return r.fail(err)
	}
	cues, err := subtitle.ParseSRT(clock.Canonical, strings.NewReader(srt), subtitle.DefaultLimits())
	if err == nil {
		return r.fail(mserr.New(mserr.Internal, "scenario.overlap", "overlapping cues unexpectedly accepted"))
	}
	if !mserr.HasCode(err, mserr.Overlap) {
		return r.fail(err)
	}
	r.res.Cues = len(cues)
	return r.fail(withTrack(err, "subs:en"))
}

// loss writes a shuffled, lossy RTP stream, feeds the delivered packets and a
// recovery copy of every removed packet through the reorder window, and
// reports how many removed packets the window restored in sequence.
func (r *run) loss() error {
	stream, err := fixture.GenerateRTP(fixture.RTPOptions{
		Track: "audio:64k", ClockRate: 48000, FirstSeq: 1000,
		PacketPeriod: 20, Count: 500, Seed: r.opts.Seed,
		DropEvery: 50, DuplicateEvery: 37, ShuffleSeed: r.opts.Seed + 1,
	})
	if err != nil {
		return r.fail(err)
	}
	path, err := fixture.WriteRTP(r.opts.OutDir, "audio-64k.rtp", stream)
	if err != nil {
		return r.fail(err)
	}
	// Parse the delivered file back through pion/rtp so the window consumes
	// the real wire format, in the shuffled on-disk order.
	onDisk, err := fixture.ReadRTP(path)
	if err != nil {
		return r.fail(err)
	}
	offsets := make(map[uint16]int64, len(stream.Packets))
	for _, p := range stream.Packets {
		offsets[p.Seq] = p.Offset
	}
	delivered := make([]fixture.RTPPacket, 0, len(onDisk))
	for _, p := range onDisk {
		delivered = append(delivered, fixture.RTPPacket{
			Seq: p.SequenceNumber, Timestamp: p.Timestamp,
			Offset: offsets[p.SequenceNumber], Payload: p.Payload, Marker: p.Marker,
		})
	}
	missing := stream.MissingSeqs()
	r.res.Packets = len(delivered)
	r.res.MissingPackets = len(missing)
	// The recovery copies model a retransmit channel: each removed packet is
	// available a short, fixed number of packets after its neighbours. The
	// window uses a wide reorder depth so every delayed retransmit still
	// lands before the hole is forced out; a recovery that arrived later
	// than the depth would be counted as unrecovered.
	lim := rtp.DefaultLimits()
	lim.ReorderDepth = 64
	win, err := rtp.New("audio:64k", clock.Canonical, 48000, 1000, lim)
	if err != nil {
		return r.fail(err)
	}
	if err := win.SetPacketPeriod(20); err != nil {
		return r.fail(err)
	}
	// Build a merged arrival order: delivered packets in shuffled wire order,
	// with each removal's retransmit slotted 8 sequence steps after its own
	// position.
	type arrival struct {
		seq uint16
		pkt rtp.Packet
	}
	// Recovery packets, kept in sequence order so the arrival schedule is
	// deterministic despite map-free bookkeeping.
	var recoverable []rtp.Packet
	for _, p := range stream.Packets {
		if !p.Delivered {
			recoverable = append(recoverable, toRTP(p))
		}
	}
	pending := make([]bool, len(recoverable))
	for i := range pending {
		pending[i] = true
	}
	var arrivals []arrival
	for _, p := range delivered {
		arrivals = append(arrivals, arrival{seq: p.Seq, pkt: toRTP(p)})
		// Retransmits whose 8-packet delay has elapsed relative to this
		// packet's sequence arrive now, in sequence order.
		for i, rp := range recoverable {
			if pending[i] && int16(p.Seq-rp.Seq) >= 8 {
				arrivals = append(arrivals, arrival{seq: rp.Seq, pkt: rp})
				pending[i] = false
			}
		}
	}
	for i, rp := range recoverable {
		if pending[i] {
			arrivals = append(arrivals, arrival{seq: rp.Seq, pkt: rp})
		}
	}
	out := make([]rtp.Packet, 0, len(stream.Packets))
	for _, a := range arrivals {
		if err := win.Push(a.pkt); err != nil {
			return r.fail(err)
		}
		done, _ := win.Drain(false)
		out = append(out, done...)
	}
	tail, _ := win.Flush()
	out = append(out, tail...)
	emitted := make(map[uint16]struct{}, len(out))
	for _, p := range out {
		emitted[p.Seq] = struct{}{}
	}
	recovered := 0
	for _, seq := range missing {
		if _, ok := emitted[seq]; ok {
			recovered++
		}
	}
	r.res.RecoveredPackets = recovered
	if len(missing) > 0 {
		r.res.LossRecoveryRate = float64(recovered) / float64(len(missing))
	} else {
		r.res.LossRecoveryRate = 1.0
	}
	if recovered != len(missing) {
		return r.fail(mserr.New(mserr.MissingCoverage, "scenario.loss",
			"recovered %d of %d missing packets", recovered, len(missing)))
	}
	return r.fatal
}

// withTrack labels every structured error in err with the input track, so a
// diagnostic names the source as well as the location.
func withTrack(err error, track string) error {
	var list *mserr.List
	if le, ok := err.(*mserr.List); ok {
		list = le
	}
	if list == nil {
		if e, ok := mserr.From(err); ok && e.Track == "" {
			return e.WithTrack(track)
		}
		return err
	}
	for i, e := range list.Items {
		if e.Track == "" {
			list.Items[i] = e.WithTrack(track)
		}
	}
	return list
}

// toRTP converts a fixture packet to a window packet.
func toRTP(p fixture.RTPPacket) rtp.Packet {
	return rtp.Packet{
		Seq: p.Seq, Timestamp: p.Timestamp, Payload: p.Payload,
		Marker: p.Marker, Offset: p.Offset,
	}
}
