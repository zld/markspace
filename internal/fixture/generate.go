// Package fixture generates deterministic, self-contained input trees: one
// fragmented MP4 per track plus one RTP packet stream carrying the same sample
// clocks. No external media is referenced.
package fixture

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"avpipe/internal/model"
)

// Case names a built-in fixture shape.
type Case string

const (
	CaseNormal  Case = "normal"
	CaseDamaged Case = "damaged"
)

// Options controls generation.
type Options struct {
	Case Case
	Out  string
}

// sample is one generated media sample before fault injection.
type sample struct {
	index      int
	offset     int64 // byte offset inside the media file payload
	size       int
	durationTS uint32 // ticks
	decodeTS   uint64 // ticks
}

// Fault describes injected damage for one track. It is consumed only by the
// generator; nothing about it is written into the plan.
type fault struct {
	wrapAtSample   int // clock reset just before this sample index; -1 none
	switchAtSample int // source switch flag emitted before this sample; -1 none
	truncateAt     int // drop the tail payload from this sample index; -1 none
	invalidAt      int // emit an illegal decode timestamp at this sample; -1 none
}

func noFault() fault {
	return fault{wrapAtSample: -1, switchAtSample: -1, truncateAt: -1, invalidAt: -1}
}

// Result reports what was written.
type Result struct {
	PlanPath   string
	MediaPaths []string
	RTPPaths   []string
	TrackCount int
	Samples    int
	Boundaries int
	Repairable int
	Damaged    bool
}

const videoTimescale = 90000

// Generate writes a case under opt.Out, replacing any previous tree.
func Generate(opt Options) (Result, error) {
	if opt.Out == "" {
		return Result{}, fmt.Errorf("fixture: output directory is required")
	}
	if opt.Case != CaseNormal && opt.Case != CaseDamaged {
		return Result{}, fmt.Errorf("fixture: unknown case %q (want %q or %q)", opt.Case, CaseNormal, CaseDamaged)
	}
	if err := os.RemoveAll(opt.Out); err != nil {
		return Result{}, fmt.Errorf("fixture: clear %s: %w", opt.Out, err)
	}
	mediaDir := filepath.Join(opt.Out, "media")
	rtpDir := filepath.Join(opt.Out, "rtp")
	for _, dir := range []string{mediaDir, rtpDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return Result{}, fmt.Errorf("fixture: mkdir %s: %w", dir, err)
		}
	}

	plan := spec(opt.Case)
	// Faults are generator-only: only the resulting bytes are written, so the
	// scanner and repair stages must rediscover them from media and RTP.
	// Normal input already contains the two recoverable boundary shapes a
	// real timeline produces: one source restart and one 32-bit clock wrap.
	switchOnly := noFault()
	switchOnly.switchAtSample = 4
	wrapOnly := noFault()
	wrapOnly.wrapAtSample = 8
	faults := map[int]fault{1: switchOnly, 2: wrapOnly}
	if opt.Case == CaseDamaged {
		// Track 1 keeps its source switch, track 2 wraps and loses its tail
		// block to truncation, and track 3 carries an illegal timestamp that
		// must stop only that track.
		faults[1] = switchOnly
		wrapTrunc := noFault()
		wrapTrunc.wrapAtSample = 4
		wrapTrunc.truncateAt = 9
		faults[2] = wrapTrunc
		badStamp := noFault()
		badStamp.invalidAt = 5
		faults[3] = badStamp
	}

	res := Result{PlanPath: filepath.Join(opt.Out, "plan.json"), TrackCount: len(plan.Tracks), Boundaries: len(plan.Cuts), Damaged: opt.Case == CaseDamaged}
	for _, t := range plan.Tracks {
		tf := noFault()
		if f, ok := faults[t.ID]; ok {
			tf = f
			res.Repairable += countRepairable(f)
		}
		samples, nextNS := buildSamples(t, plan)
		_ = nextNS
		mediaPath := filepath.Join(mediaDir, t.Media)
		if err := writeMedia(mediaPath, t, plan, samples, tf); err != nil {
			return Result{}, err
		}
		rtpPath := filepath.Join(rtpDir, t.RTP)
		if err := writeRTP(rtpPath, t, plan, samples, tf); err != nil {
			return Result{}, err
		}
		res.MediaPaths = append(res.MediaPaths, mediaPath)
		res.RTPPaths = append(res.RTPPaths, rtpPath)
		res.Samples += len(samples)
	}

	plan.Tracks = append([]model.PlanTrack(nil), plan.Tracks...)
	blob, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return Result{}, fmt.Errorf("fixture: marshal plan: %w", err)
	}
	blob = append(blob, '\n')
	if err := os.WriteFile(res.PlanPath, blob, 0o644); err != nil {
		return Result{}, fmt.Errorf("fixture: write plan: %w", err)
	}
	return res, nil
}

// countRepairable counts boundary corrections (wrap, source switch) that the
// repair stage will emit; truncation is an intra-track observation, not a
// boundary correction.
func countRepairable(f fault) int {
	n := 0
	if f.wrapAtSample >= 0 {
		n++
	}
	if f.switchAtSample >= 0 {
		n++
	}
	return n
}

// spec builds the editorial plan for each case. Three tracks, six cut points
// (two per track) and six transition segments across the shared boundaries.
func spec(c Case) model.Plan {
	edits := func(n int) []model.Edit {
		return []model.Edit{
			{Samples: n / 3, Source: "clip-a"},
			{Samples: n / 3, Source: "clip-b"},
			{Samples: n - 2*(n/3), Source: "clip-c"},
		}
	}
	plan := model.Plan{
		Version:        1,
		Case:           string(c),
		Timescale:      videoTimescale,
		SampleDuration: 3000,
		Tracks: []model.PlanTrack{
			{ID: 1, Kind: "video", Media: "track1.mp4", RTP: "track1.rtp", Samples: 12, Edits: edits(12)},
			{ID: 2, Kind: "video", Media: "track2.mp4", RTP: "track2.rtp", Samples: 12, Edits: edits(12)},
			{ID: 3, Kind: "audio", Media: "track3.mp4", RTP: "track3.rtp", Samples: 12, Edits: edits(12)},
		},
	}
	for _, t := range plan.Tracks {
		for i, start := range t.EditStarts() {
			if i == 0 {
				continue
			}
			plan.Cuts = append(plan.Cuts, model.Cut{Track: t.ID, EditIndex: i, SampleIndex: start})
		}
	}
	for i := 0; i < len(plan.Tracks); i++ {
		from := plan.Tracks[i]
		to := plan.Tracks[(i+1)%len(plan.Tracks)]
		for _, start := range from.EditStarts()[1:] {
			plan.Transitions = append(plan.Transitions, model.Transition{
				FromTrack: from.ID, ToTrack: to.ID, Boundary: start, Kind: "crossfade",
			})
		}
	}
	return plan
}

// buildSamples lays out sample payloads for one track and returns the end
// clock in nanoseconds used to schedule RTP send times.
func buildSamples(t model.PlanTrack, plan model.Plan) ([]sample, int64) {
	count := t.TrackSamples()
	samples := make([]sample, 0, count)
	dur := plan.SampleDuration
	if t.Kind == "audio" {
		dur = plan.Timescale / 50 // 20 ms frames
	}
	var offset int64
	var decodeTS uint64
	const mdatPayloadStart = 0 // offsets are relative to mdat payload start
	for i := 0; i < count; i++ {
		size := 240 + (i*37)%160
		if t.Kind == "audio" {
			size = 96 + (i*13)%64
		}
		samples = append(samples, sample{
			index: i, offset: offset + mdatPayloadStart, size: size,
			durationTS: dur, decodeTS: decodeTS,
		})
		offset += int64(size)
		decodeTS += uint64(dur)
	}
	endNS, _ := model.TicksToNS(int64(decodeTS), plan.Timescale)
	return samples, endNS
}
