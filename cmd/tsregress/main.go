// Command tsregress is a terminal-only media-processing kernel demo. It
// generates a self-contained multi-bitrate corpus, runs every rendition
// through the checkpointed pipeline, measures offscreen evidence for each
// published fragment, prints a deterministic summary and exits with a code
// the shell can branch on:
//
//	0  no anomalies
//	2  locatable anomalies were detected
//	3  the input or the checkpoint index could not be recovered
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"tsregress/internal/clock"
	"tsregress/internal/engine"
	"tsregress/internal/evidence"
	"tsregress/internal/fault"
	"tsregress/internal/fixture"
	"tsregress/internal/mp4probe"
	"tsregress/internal/rendition"
)

// Exit codes are part of the contract.
const (
	exitClean   = 0
	exitAnomaly = 2
	exitFatal   = 3
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		usage(os.Stdout)
		return exitClean
	}
	switch args[0] {
	case "demo":
		return cmdDemo(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", args[0])
		usage(os.Stderr)
		return exitFatal
	}
}

func usage(w *os.File) {
	fmt.Fprintf(w, `tsregress — checkpointed multi-bitrate TS regression kernel

usage:
  tsregress demo --work DIR [--inject LIST] [--checkpoint-every N] [--resume]
                 [--no-decode] [--quiet]

demo generates a self-contained multi-bitrate corpus under DIR, runs every
rendition through the RTP/TS/PSI/PCR pipeline with block checkpoints, decodes
each published fragment off screen and prints the anomaly list.

flags:
  --work DIR              output directory (fixtures, checkpoints, reports)
  --inject LIST           all, none, or a comma list of: reorder, duplicates,
                          burst-loss, pcr-wrap, psi-crc, psi-version,
                          truncated, corrupt-checkpoint, bandwidth
  --checkpoint-every N    input packets per checkpoint block (default 64)
  --resume                trust verified checkpoints and recompute damaged ones
  --no-decode             skip FFmpeg evidence measurement
  --quiet                 print only the summary counts
  --corrupt-checkpoint    damage one committed block so a later --resume recovers
  --no-ffmpeg             synthetic corpus without FFmpeg (no decoded evidence)

exit codes: 0 clean, 2 locatable anomalies, 3 unrecoverable input or index
`)
}

// demoOptions is the parsed command line.
type demoOptions struct {
	work            string
	inject          string
	checkpointEvery int
	resume          bool
	noDecode        bool
	quiet           bool
	corruptCheck    bool
	noFFmpeg        bool
}

func cmdDemo(args []string) int {
	var opt demoOptions
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.StringVar(&opt.work, "work", ".tmp", "output directory")
	fs.StringVar(&opt.inject, "inject", "all", "injection classes")
	fs.IntVar(&opt.checkpointEvery, "checkpoint-every", 64, "input packets per checkpoint block")
	fs.BoolVar(&opt.resume, "resume", false, "resume from verified checkpoints")
	fs.BoolVar(&opt.noDecode, "no-decode", false, "skip FFmpeg evidence")
	fs.BoolVar(&opt.quiet, "quiet", false, "print summary counts only")
	fs.BoolVar(&opt.corruptCheck, "corrupt-checkpoint", false,
		"after the run, damage one committed checkpoint block so the next --resume must recover")
	fs.BoolVar(&opt.noFFmpeg, "no-ffmpeg", false,
		"generate a synthetic corpus without FFmpeg; evidence is reported as unavailable")
	if err := fs.Parse(args); err != nil {
		return exitFatal
	}
	injections, err := fixture.ParseInjections(opt.inject)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tsregress: %v\n", err)
		return exitFatal
	}
	// The checkpoint injection class is not a media edit: it means "after
	// writing the index, damage one committed block" so the same command
	// line exercises recovery.
	if injections.CorruptCheck {
		opt.corruptCheck = true
	}
	if err := os.MkdirAll(opt.work, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "tsregress: work dir: %v\n", err)
		return exitFatal
	}
	work, err := filepath.Abs(opt.work)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tsregress: work dir: %v\n", err)
		return exitFatal
	}
	opt.work = work
	return demo(opt, injections)
}

// renditionRun is everything one rendition produced.
type renditionRun struct {
	summary  *engine.Summary
	evidence map[string]*evidence.Result
	tracks   map[string][]int
}

func demo(opt demoOptions, inj fixture.Injections) int {
	h := newPrinter(opt.quiet)
	h.printf("work: %s\n", opt.work)
	h.printf("injections: %s\n", strings.Join(inj.Labels(), ","))
	if len(inj.Labels()) == 0 {
		h.printf("injections: none\n")
	}

	m, err := fixture.Generate(fixture.Options{
		Dir: opt.work, DurationMS: 3200, Seed: 7, Inject: inj,
		NoFFmpeg: opt.noFFmpeg,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "tsregress: generate: %v\n", err)
		return exitFatal
	}
	manifestPath := filepath.Join(opt.work, "manifest.json")
	if err := fixture.WriteManifest(manifestPath, m); err != nil {
		fmt.Fprintf(os.Stderr, "tsregress: manifest: %v\n", err)
		return exitFatal
	}

	var runs []renditionRun
	var allEvents []fault.Event
	indexCorrupt := false
	for _, r := range m.Renditions {
		cap, err := fixture.LoadCapture(fixture.CapturePath(opt.work, r.Name))
		if err != nil {
			fmt.Fprintf(os.Stderr, "tsregress: capture %s: %v\n", r.Name, err)
			return exitFatal
		}
		var prev *engine.Summary
		if opt.resume {
			prev = loadState(opt.work, r.Name)
		}
		sum, err := engine.Run(engine.Options{
			Capture: cap, Dir: filepath.Join(opt.work, "index", r.Name),
			CheckpointEvery: opt.checkpointEvery, Resume: opt.resume,
			InjectCorruption: opt.corruptCheck, PreviousState: prev,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "tsregress: %s: %v\n", r.Name, err)
			return exitFatal
		}
		indexCorrupt = indexCorrupt || sum.IndexCorrupt
		allEvents = append(allEvents, sum.Events...)
		runs = append(runs, renditionRun{summary: sum})
		if err := saveState(opt.work, r.Name, sum); err != nil {
			fmt.Fprintf(os.Stderr, "tsregress: state %s: %v\n", r.Name, err)
			return exitFatal
		}
		h.printf("\n[%s] %d RTP packets -> %d TS packets, %d anomalies\n",
			r.Name, sum.PacketTotal, sum.TSPackets, sum.Anomalies)
		h.printf("  blocks: total=%d trusted=%d recomputed=%d resumed=%v\n",
			sum.BlocksTotal, sum.BlocksTrusted, sum.BlocksRecomputed, sum.Resumed)
		h.printf("  digest: %s\n", sum.Digest)
	}

	// Offscreen evidence and manifest association per rendition.
	evByRendition := map[string]map[string]*evidence.Result{}
	rep := rendition.Report{}
	for i, r := range m.Renditions {
		evs := map[string]*evidence.Result{}
		for _, seg := range r.Segments {
			key := fmt.Sprintf("%s#%d", r.Name, seg.Index)
			p := filepath.Join(opt.work, seg.TSFile)
			res, err := evidence.Measure(p, evidence.Options{NoDecode: opt.noDecode})
			if err != nil {
				fmt.Fprintf(os.Stderr, "tsregress: evidence %s: %v\n", key, err)
				return exitFatal
			}
			evs[key] = res
		}
		evByRendition[r.Name] = evs
		runs[i].evidence = evs
		tracks := map[string][]int{}
		for name, pid := range runs[i].summary.PIDs {
			if pid > 0 {
				tracks[name] = []int{pid}
			}
		}
		runs[i].tracks = tracks
	}
	rep = compareAll(m, opt, evByRendition, allEvents, runs)

	// Persist the anomaly list and the comparison as deterministic JSON.
	if err := writeReports(opt.work, runs, rep, allEvents); err != nil {
		fmt.Fprintf(os.Stderr, "tsregress: reports: %v\n", err)
		return exitFatal
	}

	printSummary(h, runs, rep)
	return exitCode(runs, rep, indexCorrupt)
}

// compareAll runs the manifest association once per rendition so a parsing
// anomaly is attributed only to the rendition it came from.
func compareAll(m *fixture.Manifest, opt demoOptions, evs map[string]map[string]*evidence.Result, events []fault.Event, runs []renditionRun) rendition.Report {
	frameNS, err := clock.FramePeriod(int64(m.FrameRateNum), int64(m.FrameRateDen))
	if err != nil || frameNS <= 0 {
		frameNS = 40_000_000
	}
	merged := rendition.Report{Issues: []fault.Event{}}
	for i, r := range m.Renditions {
		mr := rendition.ManifestRendition{Name: r.Name, VideoBPS: r.VideoBPS}
		containers := map[string]*mp4probe.File{}
		evMap := map[string]*rendition.Evidence{}
		actual := map[string]string{}
		// Each fragment's transport stream is remuxed with a fresh time
		// base, so its absolute PTS says nothing about its position in the
		// rendition. Rebase evey fragment onto the manifest timeline using
		// its own placement; the evidence then measures media duration and
		// alignment, not the muxer's arbitrary epoch.
		refNS := int64(0)
		mr.ReferencePTSNS = refNS
		for _, seg := range r.Segments {
			key := fmt.Sprintf("%s#%d", r.Name, seg.Index)
			mr.Segments = append(mr.Segments, rendition.ManifestSegment{
				Index: seg.Index, Name: key, StartNS: seg.StartMS * 1_000_000,
				ClaimedNS: seg.DurationMS * 1_000_000, VideoFrames: seg.VideoFrames,
				Hash: seg.Hash,
			})
			if seg.MP4File != "" {
				if f, err := mp4probe.Probe(filepath.Join(opt.work, seg.MP4File)); err == nil {
					containers[key] = f
				}
			}
			if seg.MP4File != "" {
				if h, err := fixture.HashFile(filepath.Join(opt.work, seg.MP4File)); err == nil {
					actual[key] = h
				}
			}
			if e := evs[r.Name][key]; e != nil && e.Decoded {
				evMap[key] = &rendition.Evidence{
					Frames: e.Frames, FrameHashes: e.FrameHashes,
					PixelMean: e.PixelMean, PixelStddev: e.PixelStddev,
					LoudnessLUFS: e.LoudnessLUFS, TruePeakDBFS: e.TruePeakDBFS,
					VideoDurationNS: e.VideoDurationNS, AudioDurationNS: e.AudioDurationNS,
					FirstVideoPTSNS: e.FirstVideoPTSNS, FramePeriodNS: e.FramePeriodNS,
					Decoded: true,
				}
			}
		}
		rm := rendition.Manifest{FrameRateNum: m.FrameRateNum, FrameRateDen: m.FrameRateDen,
			Renditions: []rendition.ManifestRendition{mr}}
		rep := rendition.Compare(rendition.Inputs{
			Manifest: rm, Container: containers, Evidence: evMap,
			Events: runs[i].summary.Events, Tracks: runs[i].tracks,
			ActualHash: actual, NoContainer: opt.noFFmpeg,
		}, frameNS)
		merged.Segments = append(merged.Segments, rep.Segments...)
		merged.Issues = append(merged.Issues, rep.Issues...)
		for _, a := range rep.Affected {
			a.Rendition = r.Name
			merged.Affected = append(merged.Affected, a)
		}
		merged.Limitations = append(merged.Limitations, rep.Limitations...)
	}
	return merged
}

// keysFor returns the segment keys of a rendition in order.
func keysFor(name string, segs []fixture.Segment) []string {
	out := make([]string, len(segs))
	for i, s := range segs {
		out[i] = fmt.Sprintf("%s#%d", name, s.Index)
	}
	return out
}

// exitCode applies the documented contract.
func exitCode(runs []renditionRun, rep rendition.Report, indexCorrupt bool) int {
	for _, r := range runs {
		if r.summary.IndexCorrupt {
			return exitFatal
		}
	}
	if len(rep.Issues) > 0 {
		return exitAnomaly
	}
	// Parsing anomalies that are fully recovered still count as locatable
	// anomalies; only a clean run exits zero.
	for _, r := range runs {
		if r.summary.Anomalies > 0 {
			return exitAnomaly
		}
	}
	return exitClean
}

// writeReports persists the per-rendition summaries, the anomaly list and
// the comparison.
func writeReports(work string, runs []renditionRun, rep rendition.Report, events []fault.Event) error {
	dir := filepath.Join(work, "reports")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var sums []*engine.Summary
	for _, r := range runs {
		sums = append(sums, r.summary)
	}
	sorted := append([]fault.Event(nil), events...)
	sort.Stable(fault.List(sorted))
	if err := writeJSON(filepath.Join(dir, "anomalies.json"), sorted); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, "summaries.json"), sums); err != nil {
		return err
	}
	return writeJSON(filepath.Join(dir, "comparison.json"), rep)
}

// statePath is where a rendition's last summary is stored so a later resume
// can rebuild counters without rereading a fully checkpointed input.
func statePath(work, rendition string) string {
	return filepath.Join(work, "index", rendition, "state.json")
}

func saveState(work, rendition string, s *engine.Summary) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	p := statePath(work, rendition)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o644)
}

func loadState(work, rendition string) *engine.Summary {
	b, err := os.ReadFile(statePath(work, rendition))
	if err != nil {
		return nil
	}
	var s engine.Summary
	if err := json.Unmarshal(b, &s); err != nil {
		return nil
	}
	return &s
}

func writeJSON(path string, v interface{}) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
