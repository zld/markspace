package pipeline

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"archivectl/internal/asset"
	"archivectl/internal/cache"
	"archivectl/internal/checkpoint"
	"archivectl/internal/clock"
	"archivectl/internal/mp4"
	"archivectl/internal/report"
	"archivectl/internal/rtp"
	"archivectl/internal/subtitle"
)

// Run executes every stage, honouring resumption and fault injection.
func (e *Engine) Run() (*Run, error) {
	rec, err := e.loadOrCreateState()
	if err != nil {
		return nil, err
	}
	run := &Run{
		Recovery:  *rec,
		Indexes:   e.results,
		Subtitles: e.subs,
		RTP:       e.rtps,
	}
	// A checkpoint that shows an interrupted save leaves a stray .tmp file.
	// Purge it before resuming; the completed checkpoint remains authoritative.
	purged, _ := e.ckpt.CleanupStaging()
	// Half-built pipeline artifacts are purged too, so a resumed run can
	// never observe a partially written merge or report.
	purged += e.purgeStaging()
	if purged > 0 {
		run.Recovery.StagingPurged = purged
	}

	e.st.SnapshotPrev()
	// SnapshotPrev is only meaningful for a prior complete run; a fresh
	// checkpoint must not present itself as a rollback target.
	if len(e.st.Stages) == 0 && e.st.Manifest == "" {
		e.st.Prev = nil
	}

	prevDigest := e.st.Manifest
	stages := []struct {
		name string
		fn   func() error
	}{
		{checkpoint.StageDiscover, e.stageDiscover},
		{checkpoint.StageIndex, e.stageIndex},
		{checkpoint.StageSubtitle, e.stageSubtitle},
		{checkpoint.StageMerge, e.stageMerge},
		{checkpoint.StageReport, e.stageReport},
	}

	for _, st := range stages {
		if e.opts.TearPreviousCheckpointAt == st.name {
			// Simulate losing this stage's checkpoint write: the durable copy
			// is replaced by a truncated .tmp and the process stops. The next
			// run must purge the stray file and rebuild from scratch.
			if err := e.ckpt.TearOnDisk(e.opts.RunID); err != nil {
				return nil, err
			}
			e.addClockError("pipeline", clock.New(clock.CodeInterrupted, clock.ErrInterrupted,
				"injected torn checkpoint after stage "+st.name), false, st.name)
			run.Errors = e.errors
			run.ExitCode = ExitRecovery
			run.Manifest = e.buildManifest(run)
			run.Manifest.ExitCode = ExitRecovery
			digest, _ := run.Manifest.Digest()
			run.Digest = digest
			return run, nil
		}
		fp, ferr := e.stageInputFingerprint(st.name)
		if ferr != nil {
			// An input that cannot be hashed is reported and the stage fails.
			e.addClockError("pipeline", ferr, false, st.name)
			e.st.FailStage(st.name, ferr.Error(), e.now())
			_ = e.save()
			run.Errors = e.errors
			run.ExitCode = e.classifyExit(clock.CodeOf(ferr))
			run.Manifest = e.buildManifest(run)
			run.Manifest.ExitCode = run.ExitCode
			digest, _ := run.Manifest.Digest()
			run.Digest = digest
			return run, nil
		}
		if !e.st.NeedsStage(st.name, fp) {
			run.Recovery.Skipped = appendUnique(run.Recovery.Skipped, st.name)
			run.Recovery.StagesSkipped++
			e.hydrateStage(st.name)
			if st.name == checkpoint.StageIndex {
				// The index stage is skipped, so no probe runs; revalidate the
				// caches directly so the report still states what was reused.
				e.probeCaches()
			}
			continue
		}
		// Input fingerprint changed: drop this stage and everything after it.
		if ss, ok := e.st.Stages[st.name]; ok && ss.Status == "complete" && ss.InputFinger != fp {
			dropped := e.st.InvalidateFrom(st.name)
			run.Recovery.Rerun = append(run.Recovery.Rerun, dropped...)
		}
		if run.Recovery.ResumeFrom == "" {
			run.Recovery.ResumeFrom = st.name
		}
		if err := e.st.BeginStage(st.name, fp, e.now()); err != nil {
			return nil, err
		}
		if err := st.fn(); err != nil {
			e.st.FailStage(st.name, err.Error(), e.now())
			_ = e.save()
			return e.handleStageFailure(run, st.name, err)
		}
		if e.opts.InterruptAtStage == st.name {
			// The stage's checkpoint is already durably on disk. Simulate the
			// process dying here without marking the stage failed: a later
			// run resumes from the following stage.
			e.addClockError("pipeline", clock.New(clock.CodeInterrupted, clock.ErrInterrupted,
				"injected interruption after checkpoint "+st.name), false, st.name)
			run.Errors = e.errors
			run.ExitCode = ExitRecovery
			run.Manifest = e.buildManifest(run)
			run.Manifest.ExitCode = ExitRecovery
			digest, _ := run.Manifest.Digest()
			run.Digest = digest
			return run, nil
		}
		if e.opts.FailStage == st.name {
			injected := clock.New(clock.CodeInterrupted, clock.ErrInterrupted, "injected failure at stage "+st.name)
			e.st.FailStage(st.name, injected.Error(), e.now())
			_ = e.save()
			return e.handleStageFailure(run, st.name, injected)
		}
	}

	// Everything completed. The exit code is part of the manifest digest, so
	// it must be finalised before the digest is computed and persisted.
	e.st.Staging = nil
	e.st.HalfBuilt = 0
	run.Errors = e.errors
	run.ExitCode = e.classifyExit("")
	run.Recovery.Resumed = len(run.Recovery.Skipped) > 0
	run.Manifest = e.buildManifest(run)
	run.Manifest.ExitCode = run.ExitCode
	run.Manifest.HalfBuilt = e.halfBuiltCount()
	digest, derr := run.Manifest.Digest()
	if derr != nil {
		return nil, derr
	}
	run.Digest = digest
	run.CacheEvents = append([]CacheEvent(nil), e.events...)
	run.CacheStats = e.store.Stats()
	run.SameDigest = prevDigest != "" && prevDigest == digest
	run.Previous = prevDigest
	e.st.Manifest = digest
	if e.opts.SkipCheckpointWrite {
		return run, nil
	}
	if e.opts.TearCheckpointWrite {
		// Lose the final checkpoint write: only a truncated .tmp survives.
		if err := e.ckpt.TearOnDisk(e.opts.RunID); err != nil {
			return nil, err
		}
		run.ExitCode = ExitRecovery
		run.Manifest.ExitCode = ExitRecovery
		return run, nil
	}
	if err := e.save(); err != nil {
		if clock.CodeOf(err) == clock.CodeInterrupted {
			return e.handleStageFailure(run, checkpoint.StageReport, err)
		}
		return nil, err
	}
	return run, nil
}

// classifyExit maps error state to the CLI exit contract.
func (e *Engine) classifyExit(code string) int {
	switch code {
	case clock.CodeInterrupted, clock.CodeRecovery, clock.CodeRollback:
		return ExitRecovery
	case clock.CodeCheckpoint:
		return ExitRecovery
	case clock.CodeInput, clock.CodeMP4Structure, clock.CodeMP4Box,
		clock.CodeTruncated, clock.CodeCueOutOfRange, clock.CodeBadTimecode,
		clock.CodeFieldRange, clock.CodeCueRange, clock.CodeSubtitle:
		return ExitInput
	}
	if e.damaged || e.hasDamagedInputs() {
		return ExitInput
	}
	return ExitOK
}

// handleStageFailure builds a partial report and decides the exit code.
func (e *Engine) handleStageFailure(run *Run, stage string, cause error) (*Run, error) {
	run.Errors = e.errors
	run.ExitCode = e.classifyExit(clock.CodeOf(cause))
	run.Manifest = e.buildManifest(run)
	run.Manifest.ExitCode = run.ExitCode
	run.Manifest.Recovery.Rerun = appendUnique(run.Manifest.Recovery.Rerun, stage)
	digest, _ := run.Manifest.Digest()
	run.Digest = digest
	return run, nil
}

// hydrateStage repopulates in-memory state from a stage's persisted artifact
// when that stage is skipped. This is what makes resumption cheap: no work is
// redone, but later stages still have their inputs.
func (e *Engine) hydrateStage(stage string) {
	switch stage {
	case checkpoint.StageIndex:
		e.loadIndexArtifact()
	case checkpoint.StageSubtitle:
		e.loadSubtitleArtifact()
	}
}

func appendUnique(list []string, items ...string) []string {
	seen := map[string]bool{}
	for _, s := range list {
		seen[s] = true
	}
	for _, it := range items {
		if !seen[it] {
			list = append(list, it)
			seen[it] = true
		}
	}
	return list
}

// stageDiscover verifies each declared input exists and hashes it, producing
// the discovery artifact that later stages key on.
func (e *Engine) stageDiscover() error {
	type discovered struct {
		Path    string `json:"path"`
		Role    string `json:"role"`
		Program string `json:"program"`
		Size    int64  `json:"size"`
		Digest  string `json:"sha256"`
	}
	var found []discovered
	for _, in := range e.inputs {
		digest, size, err := e.fingerprintFile(in.Path)
		if err != nil {
			e.addClockError("asset", err, false, checkpoint.StageDiscover)
			return err
		}
		found = append(found, discovered{Path: in.Path, Role: string(in.Role), Program: in.Program, Size: size, Digest: digest})
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].Path < found[j].Path })
	body, err := json.Marshal(found)
	if err != nil {
		return clock.Wrap(clock.CodeManifest, err)
	}
	digest := asset.DigestBytes(body)
	e.st.CompleteStage(checkpoint.StageDiscover, digest, nil, nil, map[string]string{"inputs": fmt.Sprint(len(found))}, e.now())
	return e.save()
}

// stageIndex builds or reuses the MP4 index for each video input.
func (e *Engine) stageIndex() error {
	var cacheKeys []string
	var raws []rawInput
	for _, in := range e.inputs {
		if in.Role != RoleVideo {
			continue
		}
		raw, size, err := e.fingerprintFile(in.Path)
		if err != nil {
			e.addClockError("asset", err, false, checkpoint.StageIndex)
			return err
		}
		raws = append(raws, rawInput{Path: in.Path, Raw: raw, Size: size})
		idx := e.indexVideo(in.Path, raw, size)
		if idx == nil {
			continue
		}
		e.results[in.Path] = idx
		if idx.ContentDigest != "" {
			cacheKeys = append(cacheKeys, asset.ContentKey(idx.ContentDigest))
		}
		if idx.ContainerDigest != "" {
			cacheKeys = append(cacheKeys, asset.ContainerKey(idx.ContainerDigest))
		}
	}
	digest := asset.DigestBytes([]byte(indexSummary(e.results)))
	path := filepath.Join(e.opts.WorkDir, "index.json")
	body, err := marshalStable(indexArtifact{
		Indexes: sortedIndexes(e.results),
		Raw:     raws,
		Errors:  e.errorsForStage(checkpoint.StageIndex),
		Damaged: e.damaged,
	})
	if err != nil {
		return err
	}
	if err := writeAtomic(path, body); err != nil {
		e.addClockError("pipeline", err, false, checkpoint.StageIndex)
		return err
	}
	e.st.CompleteStage(checkpoint.StageIndex, digest, []string{path}, cacheKeys, map[string]string{"indexed": fmt.Sprint(len(e.results))}, e.now())
	return e.save()
}

// rawInput records the raw file digest used for source revalidation.
type rawInput struct {
	Path string `json:"path"`
	Raw  string `json:"raw_sha256"`
	Size int64  `json:"size"`
}

// indexArtifact is the persisted output of the index stage. Recorded issues
// travel with the artifact so a resumed run reports exactly what the original
// run reported; otherwise skipping the stage would silently drop errors and
// change the manifest digest.
type indexArtifact struct {
	Indexes []*mp4.Index         `json:"indexes"`
	Raw     []rawInput           `json:"raw"`
	Errors  []report.ErrorRecord `json:"errors"`
	Damaged bool                 `json:"damaged"`
}

// sortedIndexes returns indexes ordered by path for deterministic artifacts.
func sortedIndexes(results map[string]*mp4.Index) []*mp4.Index {
	paths := make([]string, 0, len(results))
	for p := range results {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	out := make([]*mp4.Index, 0, len(paths))
	for _, p := range paths {
		out = append(out, results[p])
	}
	return out
}

// loadIndexArtifact restores indexes from a prior run's index stage output.
func (e *Engine) loadIndexArtifact() (map[string]rawInput, bool) {
	path := filepath.Join(e.opts.WorkDir, "index.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var art indexArtifact
	if err := unmarshalStable(data, &art); err != nil {
		return nil, false
	}
	for _, idx := range art.Indexes {
		if idx != nil {
			e.results[idx.Path] = idx
		}
	}
	raws := map[string]rawInput{}
	for _, r := range art.Raw {
		raws[r.Path] = r
	}
	e.replayErrors(art.Errors, art.Damaged)
	return raws, true
}

// indexVideo parses a video and stores its index in the content-addressed
// cache, validating reuse against the exact source digest.
func (e *Engine) indexVideo(path, raw string, size int64) *mp4.Index {
	idx, err := mp4.IndexFile(path, mp4.Options{MaxBytes: e.opts.MaxInputBytes})
	if err != nil {
		e.addClockError("mp4", err, false, checkpoint.StageIndex)
		return nil
	}
	if idx.Truncated {
		e.markDamaged()
		for _, is := range idx.Issues {
			e.addError("mp4", is.Code, is.Offset, 0, is.Detail, true, checkpoint.StageIndex)
		}
	}
	// Content cache: keyed and source-verified by essence digest. A re-wrap
	// changes the raw bytes but not the essence, so reuse is correct; a
	// same-path replacement changes the essence digest and misses.
	contentKey := asset.ContentKey(idx.ContentDigest)
	contentSrc := cache.SourceRef{Path: path, Hash: idx.ContentDigest, Processor: asset.ProcessorVersion}
	contentHit := false
	if idx.ContentDigest != "" {
		contentHit = e.probe("content", path, contentKey, contentSrc, []byte(idx.ContentDigest))
		if contentHit {
			e.contentOK++
		}
	}
	// Container index: its cache identity is the layout digest, so a
	// metadata-only edit (same layout) still hits while a re-wrap misses.
	containerKey := asset.ContainerKey(idx.ContainerDigest)
	body, _ := json.Marshal(idx)
	containerSrc := cache.SourceRef{Path: path, Hash: idx.ContainerDigest, Processor: asset.ProcessorVersion}
	containerHit := false
	if idx.ContainerDigest != "" {
		containerHit = e.probe("container", path, containerKey, containerSrc, body)
	}
	// Metadata index: its identity is the metadata digest, so essence or
	// layout edits leave it valid while a metadata edit misses.
	if idx.MetadataDigest != "" {
		metaKey := asset.MetadataKey(idx.MetadataDigest)
		metaSrc := cache.SourceRef{Path: path, Hash: idx.MetadataDigest, Processor: asset.ProcessorVersion}
		e.probe("metadata", path, metaKey, metaSrc, []byte(idx.MetadataDigest))
	}
	_ = contentHit
	_ = containerHit
	return idx
}

// probeCaches revalidates every cache namespace for each indexed video when
// the index stage itself was skipped.
func (e *Engine) probeCaches() {
	for _, in := range e.inputs {
		if in.Role != RoleVideo {
			continue
		}
		idx, ok := e.results[in.Path]
		if !ok {
			continue
		}
		checks := []struct {
			kind   string
			key    string
			digest string
		}{
			{"content", asset.ContentKey(idx.ContentDigest), idx.ContentDigest},
			{"container", asset.ContainerKey(idx.ContainerDigest), idx.ContainerDigest},
			{"metadata", asset.MetadataKey(idx.MetadataDigest), idx.MetadataDigest},
		}
		for _, c := range checks {
			if c.digest == "" {
				continue
			}
			look := e.store.Get(c.key, cache.SourceRef{Path: in.Path, Hash: c.digest, Processor: asset.ProcessorVersion})
			ev := CacheEvent{Path: in.Path, Kind: c.kind, Status: string(look.Status)}
			if look.Hit() {
				e.hits++
				if c.kind == "content" {
					e.contentOK++
				}
			} else {
				e.misses++
				ev.Rebuilt = true
			}
			e.events = append(e.events, ev)
		}
	}
}

// probe validates a cache key against the source and records the outcome.
// On anything but a hit the caller's freshly-computed payload is stored.
func (e *Engine) probe(kind, path, key string, src cache.SourceRef, payload []byte) bool {
	look := e.store.Get(key, src)
	ev := CacheEvent{Path: path, Kind: kind, Status: string(look.Status)}
	hit := look.Hit()
	switch look.Status {
	case cache.Hit:
		e.hits++
	case cache.SourceMismatch:
		e.srcMiss++
		e.misses++
	case cache.DigestMismatch:
		e.digMiss++
		e.misses++
	case cache.ProcessorChange:
		e.procMis++
		e.misses++
	default:
		e.misses++
	}
	ev.Rebuilt = !hit
	e.events = append(e.events, ev)
	ns := namespaceFor(kind)
	if err := e.store.Put(ns, key, cache.Entry{SourcePath: src.Path, SourceHash: src.Hash, Processor: asset.ProcessorVersion}, payload); err != nil {
		e.addClockError("cache", err, true, checkpoint.StageIndex)
	}
	return hit
}

func namespaceFor(kind string) string {
	switch kind {
	case "content":
		return "content"
	case "container":
		return "container-index"
	case "metadata":
		return "metadata-index"
	}
	return kind
}

func indexSummary(results map[string]*mp4.Index) string {
	var paths []string
	for p := range results {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	h := asset.NewDigest()
	for _, p := range paths {
		idx := results[p]
		asset.WriteString(h, p)
		asset.WriteString(h, idx.ContentDigest)
		asset.WriteString(h, idx.ContainerDigest)
		asset.WriteString(h, idx.MetadataDigest)
		asset.WriteBool(h, idx.Truncated)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// stageSubtitle parses subtitle and RTP inputs, validating cue bounds when a
// matching video duration is known.
func (e *Engine) stageSubtitle() error {
	for _, in := range e.inputs {
		switch in.Role {
		case RoleSubtitle:
			e.parseSubtitle(in)
		case RoleRTP:
			e.parseRTP(in)
		}
	}
	digest := asset.DigestBytes([]byte(subtitleSummary(e.subs, e.rtps)))
	path := filepath.Join(e.opts.WorkDir, "subtitle.json")
	art := subtitleArtifact{
		Subtitles: sortedSubs(e.subs),
		RTP:       sortedRTP(e.rtps),
		Errors:    e.errorsForStage(checkpoint.StageSubtitle),
		Damaged:   e.damaged,
	}
	body, err := marshalStable(art)
	if err != nil {
		return err
	}
	if err := writeAtomic(path, body); err != nil {
		e.addClockError("pipeline", err, false, checkpoint.StageSubtitle)
		return err
	}
	e.st.CompleteStage(checkpoint.StageSubtitle, digest, []string{path}, nil, map[string]string{"subs": fmt.Sprint(len(e.subs))}, e.now())
	return e.save()
}

// subtitleArtifact persists parsed subtitle and RTP results for resumption,
// including the issues they produced.
type subtitleArtifact struct {
	Subtitles []subtitleEntry      `json:"subtitles"`
	RTP       []rtpEntry           `json:"rtp"`
	Errors    []report.ErrorRecord `json:"errors"`
	Damaged   bool                 `json:"damaged"`
}

type subtitleEntry struct {
	Path   string           `json:"path"`
	Format subtitle.Format  `json:"format"`
	Result *subtitle.Result `json:"result"`
}

type rtpEntry struct {
	Path     string        `json:"path"`
	Timeline *rtp.Timeline `json:"timeline"`
}

func sortedSubs(m map[string]subtitle.Result) []subtitleEntry {
	paths := make([]string, 0, len(m))
	for p := range m {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	out := make([]subtitleEntry, 0, len(paths))
	for _, p := range paths {
		r := m[p]
		out = append(out, subtitleEntry{Path: p, Format: r.Format, Result: &r})
	}
	return out
}

func sortedRTP(m map[string]*rtp.Timeline) []rtpEntry {
	paths := make([]string, 0, len(m))
	for p := range m {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	out := make([]rtpEntry, 0, len(paths))
	for _, p := range paths {
		out = append(out, rtpEntry{Path: p, Timeline: m[p]})
	}
	return out
}

// loadSubtitleArtifact restores parsed results from a prior run.
func (e *Engine) loadSubtitleArtifact() bool {
	path := filepath.Join(e.opts.WorkDir, "subtitle.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var art subtitleArtifact
	if err := unmarshalStable(data, &art); err != nil {
		return false
	}
	for _, s := range art.Subtitles {
		if s.Result != nil {
			e.subs[s.Path] = *s.Result
		}
	}
	for _, r := range art.RTP {
		if r.Timeline != nil {
			e.rtps[r.Path] = r.Timeline
		}
	}
	e.replayErrors(art.Errors, art.Damaged)
	return true
}

// replayErrors restores errors recorded by a skipped stage.
func (e *Engine) replayErrors(errs []report.ErrorRecord, damaged bool) {
	for _, er := range errs {
		e.addError(er.Module, er.Code, er.Offset, er.Line, er.Detail, er.Recovered, er.Stage)
	}
	if damaged {
		e.markDamaged()
	}
}

func (e *Engine) parseSubtitle(in Input) {
	data, err := e.readInput(in.Path)
	if err != nil {
		e.addClockError("subtitle", err, false, checkpoint.StageSubtitle)
		return
	}
	raw := asset.DigestBytes(data)
	format := subtitle.DetectFormat(data)
	res := subtitle.Parse(data, format)
	e.subs[in.Path] = res
	for _, is := range res.Issues {
		e.addError("subtitle", is.Code, is.Offset, is.Line, is.Detail, is.Recoverable, checkpoint.StageSubtitle)
	}
	// Bound-check against the video of the same program, if present.
	if dur := e.programDuration(in.Program); dur > 0 {
		for _, is := range subtitle.CheckBounds(res.Cues, dur) {
			e.markDamaged()
			e.addError("subtitle", is.Code, is.Offset, is.Line, is.Detail, true, checkpoint.StageSubtitle)
		}
	}
	if !res.Complete {
		e.markDamaged()
	}
	body, _ := json.Marshal(res)
	key := asset.SubtitleKey(raw)
	src := cache.SourceRef{Path: in.Path, Hash: raw, Processor: asset.ProcessorVersion}
	if res.Complete && len(res.Issues) == 0 {
		if look := e.store.Get(key, src); look.Hit() {
			e.hits++
		} else if look.Status == cache.SourceMismatch {
			e.srcMiss++
		} else {
			e.misses++
		}
		_ = e.store.Put("subtitle-parse", key, cache.Entry{SourcePath: in.Path, SourceHash: raw, Processor: asset.ProcessorVersion}, body)
	}
}

func (e *Engine) programDuration(program string) int64 {
	var best int64
	for _, in := range e.inputs {
		if in.Program != program || in.Role != RoleVideo {
			continue
		}
		if idx, ok := e.results[in.Path]; ok && idx.DurationNs > best {
			best = idx.DurationNs
		}
	}
	return best
}

func (e *Engine) parseRTP(in Input) {
	data, err := e.readInput(in.Path)
	if err != nil {
		e.addClockError("rtp", err, false, checkpoint.StageSubtitle)
		return
	}
	blobs, err := decodeRTPFile(data)
	if err != nil {
		e.addClockError("rtp", err, false, checkpoint.StageSubtitle)
		return
	}
	tl, err := rtp.Parse(blobs, rtp.Options{ClockRate: 90000})
	if err != nil {
		e.addClockError("rtp", err, false, checkpoint.StageSubtitle)
		return
	}
	e.rtps[in.Path] = tl
	for _, is := range tl.Issues {
		e.addError("rtp", is.Code, int64(is.Packet), 0, is.Detail, true, checkpoint.StageSubtitle)
	}
}

func subtitleSummary(subs map[string]subtitle.Result, rtps map[string]*rtp.Timeline) string {
	h := asset.NewDigest()
	var subPaths []string
	for p := range subs {
		subPaths = append(subPaths, p)
	}
	sort.Strings(subPaths)
	for _, p := range subPaths {
		r := subs[p]
		asset.WriteString(h, p)
		asset.WriteInt(h, int64(len(r.Cues)))
		for _, c := range r.Cues {
			asset.WriteInt(h, c.Start)
			asset.WriteInt(h, c.End)
			asset.WriteString(h, c.TextJoined())
		}
	}
	var rtpPaths []string
	for p := range rtps {
		rtpPaths = append(rtpPaths, p)
	}
	sort.Strings(rtpPaths)
	for _, p := range rtpPaths {
		tl := rtps[p]
		asset.WriteString(h, p)
		asset.WriteInt(h, tl.DurationNs)
		asset.WriteInt(h, int64(tl.PacketCount))
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// purgeStaging deletes every file under the staging directory and returns the
// number removed.
func (e *Engine) purgeStaging() int {
	dir := filepath.Join(e.opts.WorkDir, "staging")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		if err := os.Remove(filepath.Join(dir, de.Name())); err == nil {
			n++
		}
	}
	return n
}

// halfBuiltArtifacts lists staged files that recovery must delete.
func (e *Engine) halfBuiltArtifacts() []string {
	var out []string
	staging := filepathJoin(e.opts.WorkDir, "staging")
	entries, err := os.ReadDir(staging)
	if err != nil {
		return nil
	}
	for _, de := range entries {
		out = append(out, filepathJoin(staging, de.Name()))
	}
	sort.Strings(out)
	return out
}

func (e *Engine) halfBuiltCount() int { return len(e.halfBuiltArtifacts()) }

// hasDamagedInputs reports whether any input produced an unrecovered error.
func (e *Engine) hasDamagedInputs() bool {
	for _, er := range e.errors {
		if !er.Recovered {
			return true
		}
	}
	return false
}

func filepathJoin(parts ...string) string {
	out := ""
	for i, p := range parts {
		if i == 0 {
			out = p
			continue
		}
		out = out + string(os.PathSeparator) + p
	}
	return out
}
