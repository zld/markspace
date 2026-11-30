// Package pipeline is the reusable orchestration core. The CLI only drives
// this package; all parsing, transformation, manifest and validation stages
// run here in a fixed, deterministic order.
package pipeline

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"streamcheck/fixture"
	"streamcheck/ingest"
	"streamcheck/manifest"
	"streamcheck/timeline"
	"streamcheck/transform"
	"streamcheck/validate"
)

// RenditionInput locates one rendition's artifacts inside a generated tree.
type RenditionInput struct {
	ID            string
	Width, Height int
	VideoStartSeq uint16
	AudioStartSeq uint16
	VideoSSRC     uint32
	AudioSSRC     uint32
}

// Config controls a pipeline run.
type Config struct {
	InputDir   string
	Renditions []RenditionInput
	Window     int
	Stats      timeline.Stats
}

// Result is the complete outcome of one run.
type Result struct {
	Manifest      *manifest.Manifest
	Report        validate.Report
	Renditions    map[string]*timeline.Rendition
	RTP           map[string]ingest.RTPResult
	Drift         map[string]transform.DriftReport
	ErrorBag      *timeline.ErrorBag
	Align         transform.AlignmentReport
	ManifestError error
}

var (
	videoTB = timeline.Rate{Num: fixture.VideoTimeScale, Den: 1}
	audioTB = timeline.Rate{Num: fixture.AudioTimeScale, Den: 1}
	metaTB  = timeline.Rate{Num: 1000, Den: 1}
	rtp90k  = timeline.Rate{Num: fixture.VideoRTPClock, Den: 1}
	rtp48k  = timeline.Rate{Num: fixture.AudioRTPClock, Den: 1}
)

// Run executes the full parse -> transform -> manifest -> validate pipeline.
func Run(cfg Config) (*Result, error) {
	bag := &timeline.ErrorBag{}
	res := &Result{
		Renditions: map[string]*timeline.Rendition{},
		RTP:        map[string]ingest.RTPResult{},
		Drift:      map[string]transform.DriftReport{},
		ErrorBag:   bag,
	}

	for _, in := range cfg.Renditions {
		rdir := filepath.Join(cfg.InputDir, in.ID)
		ren := &timeline.Rendition{
			ID: in.ID, Kind: timeline.KindVideo,
			Width: in.Width, Height: in.Height, TimeBase: videoTB,
		}
		if err := parseFragments(rdir, in.ID, ren, bag); err != nil {
			return nil, err
		}
		parseRTPStreams(rdir, in, cfg.Window, res, bag)
		parseSidecar(rdir, in.ID, ren, bag)
		res.Renditions[in.ID] = ren
	}

	correctAllDrift(cfg, res, bag)

	// Validate event time relationships before admitting events to manifests.
	oob := validate.Events(res.Renditions, bag)

	res.Align = transform.AlignRenditions(res.Renditions, transform.DefaultAlignConfig(), bag)
	maxAlign, boundaryErrs := validate.Boundaries(res.Renditions)
	for _, e := range boundaryErrs {
		bag.Add(e)
	}
	if maxAlign > res.Align.MaxErrorTicks {
		res.Align.MaxErrorTicks = maxAlign
	}

	if !res.Align.Rejected {
		m, err := manifest.Build(res.Renditions, res.Align, manifest.DefaultPlanConfig(), cfg.Stats)
		if err != nil {
			res.ManifestError = err
			bag.Add(timeline.NewError("", timeline.StageManifest, "build", -1, false, "%v", err))
		} else {
			res.Manifest = m
		}
	}

	res.Report = validate.Build(bag, collectGaps(res), oob, maxAlign)
	return res, nil
}

// parseFragments reads every *.m4s fragment of one rendition. Video and audio
// fragments are ordered separately by their segment index so interleaved
// filenames never scramble the per-kind sequence.
func parseFragments(rdir, id string, ren *timeline.Rendition, bag *timeline.ErrorBag) error {
	entries, err := os.ReadDir(rdir)
	if err != nil {
		return err
	}
	var videoNames, audioNames []string
	for _, e := range entries {
		switch {
		case strings.HasPrefix(e.Name(), "video") && strings.HasSuffix(e.Name(), ".m4s"):
			videoNames = append(videoNames, e.Name())
		case strings.HasPrefix(e.Name(), "audio") && strings.HasSuffix(e.Name(), ".m4s"):
			audioNames = append(audioNames, e.Name())
		}
	}
	sort.Strings(videoNames)
	sort.Strings(audioNames)
	order := 0
	for _, group := range [][]string{videoNames, audioNames} {
		for _, name := range group {
			path := filepath.Join(rdir, name)
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			kind, tb := timeline.KindVideo, videoTB
			if strings.HasPrefix(name, "audio") {
				kind, tb = timeline.KindAudio, audioTB
			}
			ff := ingest.FragmentFile{
				Track: id, Kind: kind, Path: path,
				FileOffset: 0, Data: data, TimeBase: tb,
			}
			frag := ingest.ParseFragment(ff, bag)
			frag.Index = order
			order++
			ren.Segments = append(ren.Segments, frag)
		}
	}
	return nil
}

func parseRTPStreams(rdir string, in RenditionInput, window int, res *Result, bag *timeline.ErrorBag) {
	for _, kind := range []struct {
		name    string
		tb      timeline.Rate
		start   uint16
		ssrcKey string
	}{
		{"video", rtp90k, in.VideoStartSeq, in.ID + "/video"},
		{"audio", rtp48k, in.AudioStartSeq, in.ID + "/audio"},
	} {
		data, err := os.ReadFile(filepath.Join(rdir, kind.name+".rtp"))
		if err != nil {
			bag.Add(timeline.NewError(in.ID, timeline.StageParse, "rtp", -1, false, "missing %s.rtp", kind.name))
			continue
		}
		track := in.ID + "-rtp-" + kind.name
		r := ingest.ParseRTP(ingest.RTPSource{
			Track: track, TimeBase: kind.tb, Data: data, Window: window,
		}, bag)
		res.RTP[track] = r
	}
}

func parseSidecar(rdir, id string, ren *timeline.Rendition, bag *timeline.ErrorBag) {
	data, err := os.ReadFile(filepath.Join(rdir, "meta.bin"))
	if err != nil {
		bag.Add(timeline.NewError(id, timeline.StageParse, "meta", -1, false, "missing meta.bin"))
		return
	}
	ren.Events = ingest.ParseMeta(ingest.MetaSource{Track: id, Data: data, TimeBase: metaTB}, bag)
}

// correctAllDrift runs drift correction per rendition against its parsed video
// and audio sample timelines.
func correctAllDrift(cfg Config, res *Result, bag *timeline.ErrorBag) {
	for _, in := range cfg.Renditions {
		ren := res.Renditions[in.ID]
		vTrack := in.ID + "-rtp-video"
		if vr, ok := res.RTP[vTrack]; ok {
			samples := flattenSamples(ren.Segments, timeline.KindVideo)
			rep := transform.CorrectDrift(vTrack, rtp90k, vr.Packets, samples,
				transform.DefaultDriftConfig(in.VideoStartSeq), bag)
			res.Drift[vTrack] = rep
			res.RTP[vTrack] = vr
		}
		aTrack := in.ID + "-rtp-audio"
		if ar, ok := res.RTP[aTrack]; ok {
			samples := flattenSamples(ren.Segments, timeline.KindAudio)
			rep := transform.CorrectDrift(aTrack, rtp48k, ar.Packets, samples,
				transform.DefaultDriftConfig(in.AudioStartSeq), bag)
			res.Drift[aTrack] = rep
			res.RTP[aTrack] = ar
		}
	}
}

// flattenSamples concatenates one kind's samples across fragments, keeping
// native and common timing.
func flattenSamples(frags []*timeline.MediaFragment, kind string) []timeline.RawSample {
	var out []timeline.RawSample
	for _, f := range frags {
		if f.Kind != kind {
			continue
		}
		out = append(out, f.Samples...)
	}
	return out
}

func collectGaps(res *Result) map[string][]timeline.PacketGap {
	out := map[string][]timeline.PacketGap{}
	for track, r := range res.RTP {
		if len(r.Gaps) > 0 {
			out[track] = r.Gaps
		}
	}
	return out
}
