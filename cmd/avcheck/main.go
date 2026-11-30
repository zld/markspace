// Command avcheck is a thin adapter over the avcheck library. It generates
// synthetic fragmented MP4 inputs, processes them into a manifest, and
// verifies the result.
//
// Exit codes: 0 on success, 2 when input was corrupt but isolated as
// specified, and 1 for argument or unrecoverable errors.
package main

import (
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"avcheck/internal/align"
	"avcheck/internal/fault"
	"avcheck/internal/fixture"
	"avcheck/internal/fragment"
	"avcheck/internal/manifest"
	"avcheck/internal/verify"
)

const (
	exitOK      = 0
	exitError   = 1
	exitPartial = 2
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return exitError
	}
	switch args[0] {
	case "generate":
		return runGenerate(args[1:])
	case "process":
		return runProcess(args[1:])
	case "verify":
		return runVerify(args[1:])
	case "help", "-h", "--help":
		usage()
		return exitOK
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		usage()
		return exitError
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  avcheck generate --out DIR
  avcheck process  --in DIR --out DIR
  avcheck verify   --in DIR --out DIR`)
}

func fail(err error) int {
	fmt.Fprintln(os.Stderr, "error:", err)
	return exitError
}

// runGenerate writes the normal and corrupt fixture groups.
func runGenerate(args []string) int {
	fs := flag.NewFlagSet("generate", flag.ContinueOnError)
	out := fs.String("out", "", "output directory")
	if err := fs.Parse(args); err != nil {
		return exitError
	}
	if *out == "" {
		return fail(fault.New(fault.StageCLI, fault.ReasonInvalidArgument, 0, "--out is required"))
	}
	rep, err := generateAll(*out)
	if err != nil {
		return fail(err)
	}
	if err := writeAnchors(filepath.Join(*out, "normal"), rep.Representations); err != nil {
		return fail(err)
	}
	fmt.Printf("generated %d normal and %d corrupt representations in %s\n",
		len(rep.Representations), len(rep.Corrupt), *out)
	return exitOK
}

// generateAll builds the demo corpus described in the acceptance record.
func generateAll(dir string) (fixture.Report, error) {
	var rep fixture.Report
	normal := filepath.Join(dir, "normal")
	corrupt := filepath.Join(dir, "corrupt")

	// Two representations differ in channel layout, sample rate and color.
	rep1 := fixture.Spec{
		Name:          "rep-360p",
		FragmentCount: 6,
		Tracks: []fixture.Track{
			{ID: 1, Timescale: 90000, Handler: "vide", Width: 640, Height: 360,
				Color:          &fixture.Color{Primaries: 1, Transfer: 1, Matrix: 1, FullRange: true},
				SampleDuration: 3000, SampleSize: 200, SyncEvery: 2, SamplesPerFragment: 2},
			{ID: 2, Timescale: 48000, Handler: "soun", ChannelCount: 6, SampleRate: 48000,
				ChnlLayout: 3, HasChnl: true, SampleDuration: 1024, SampleSize: 60, SamplesPerFragment: 2},
		},
		SequenceOverrides: map[int]uint32{3: 42},
		TfdtOverrides:     map[[2]uint32]uint64{{4, 1}: 1000},
	}
	rep2 := fixture.Spec{
		Name:          "rep-720p",
		FragmentCount: 6,
		Tracks: []fixture.Track{
			{ID: 1, Timescale: 90000, Handler: "vide", Width: 1280, Height: 720,
				Color:          &fixture.Color{Primaries: 9, Transfer: 16, Matrix: 9, FullRange: true},
				SampleDuration: 3000, SampleSize: 400, SyncEvery: 2, SamplesPerFragment: 2},
			{ID: 2, Timescale: 44100, Handler: "soun", ChannelCount: 2, SampleRate: 44100,
				ChnlLayout: 2, HasChnl: true, SampleDuration: 1024, SampleSize: 60, SamplesPerFragment: 2},
		},
		FragmentColors: []fixture.FragmentColor{
			{Fragment: 2, TrackID: 1, Color: fixture.Color{Primaries: 1, Transfer: 1, Matrix: 1, FullRange: true}},
		},
	}
	for _, spec := range []fixture.Spec{rep1, rep2} {
		res, err := fixture.GenerateFile(normal, spec)
		if err != nil {
			return rep, err
		}
		rep.Representations = append(rep.Representations, res)
	}

	// The truncated fragment sits in the middle so the demo shows later
	// fragments still parsing across a retained time gap.
	badMdat := fixture.Spec{
		Name:              "truncated-mdat",
		FragmentCount:     4,
		TruncateFragments: []int{1},
		Tracks: []fixture.Track{
			{ID: 1, Timescale: 90000, Handler: "vide", Width: 320, Height: 180,
				Color:          &fixture.Color{Primaries: 1, Transfer: 1, Matrix: 1},
				SampleDuration: 3000, SampleSize: 120, SyncEvery: 1, SamplesPerFragment: 2},
			{ID: 2, Timescale: 48000, Handler: "soun", ChannelCount: 2, SampleRate: 48000,
				SampleDuration: 1024, SampleSize: 40, SamplesPerFragment: 2},
		},
	}
	badTimescale := fixture.Spec{
		Name:          "invalid-timescale",
		FragmentCount: 3,
		Timescale0:    true,
		Tracks: []fixture.Track{
			{ID: 1, Timescale: 90000, Handler: "vide", Width: 320, Height: 180,
				Color:          &fixture.Color{Primaries: 1, Transfer: 1, Matrix: 1},
				SampleDuration: 3000, SampleSize: 120, SyncEvery: 1, SamplesPerFragment: 2},
			{ID: 2, Timescale: 48000, Handler: "soun", ChannelCount: 2, SampleRate: 48000,
				SampleDuration: 1024, SampleSize: 40, SamplesPerFragment: 2},
		},
	}
	for _, spec := range []fixture.Spec{badMdat, badTimescale} {
		res, err := fixture.GenerateFile(corrupt, spec)
		if err != nil {
			return rep, err
		}
		rep.Corrupt = append(rep.Corrupt, res)
	}
	if err := fixture.WriteReport(dir, rep); err != nil {
		return rep, err
	}
	return rep, nil
}

// runProcess parses inputs, builds the manifest and writes result.json.
func runProcess(args []string) int {
	fs := flag.NewFlagSet("process", flag.ContinueOnError)
	in := fs.String("in", "", "input directory")
	out := fs.String("out", "", "output directory")
	if err := fs.Parse(args); err != nil {
		return exitError
	}
	if *in == "" || *out == "" {
		return fail(fault.New(fault.StageCLI, fault.ReasonInvalidArgument, 0, "--in and --out are required"))
	}
	groups, partial, err := process(*in)
	if err != nil {
		return fail(err)
	}
	for _, g := range groups {
		m := g.Manifest
		dir := filepath.Join(*out, m.Group)
		if err := writeManifest(filepath.Join(dir, "manifest.json"), m); err != nil {
			return fail(err)
		}
		fmt.Printf("group %s: %d representations, %d segments, %d corrupt fragments isolated, %d gaps, %d faults\n",
			m.Group, len(m.Representations), len(m.Segments), m.CorruptFragments, m.GapCount, len(m.Faults))
	}
	if partial {
		return exitPartial
	}
	return exitOK
}

// group is one set of representations that share a manifest.
type group struct {
	name   string
	files  []string
	inputs []manifest.Input
	fatal  []error
}

// process walks every input group below inDir and writes one manifest per
// group. A corrupt file is isolated inside its group; a file that cannot be
// parsed at all is skipped and the remaining files still produce a manifest.
func process(inDir string) ([]verify.Group, bool, error) {
	groups, err := collectGroups(inDir)
	if err != nil {
		return nil, false, err
	}
	if len(groups) == 0 {
		return nil, false, fault.New(fault.StageCLI, fault.ReasonMissingBox, 0,
			"no input files found in %s", inDir)
	}
	var out []verify.Group
	partial := false
	for _, g := range groups {
		if len(g.inputs) == 0 {
			return nil, false, fault.New(fault.StageCLI, fault.ReasonUnrecoverable, 0,
				"group %q has no usable input", g.name)
		}
		m, err := manifest.Build(g.inputs)
		if err != nil {
			return nil, partial, err
		}
		m.Group = g.name
		out = append(out, verify.Group{Manifest: m, Inputs: g.inputs})
		// A file that could not be parsed at all, or a fragment that was
		// isolated inside a usable file, makes the run partial.
		if len(g.fatal) > 0 || m.CorruptFragments > 0 {
			partial = true
		}
	}
	return out, partial, nil
}

// collectGroups discovers input groups under dir. A directory holding .mp4
// files is one group; otherwise subdirectories are visited in name order.
func collectGroups(dir string) ([]group, error) {
	files, err := listInputs(dir)
	if err != nil {
		return nil, err
	}
	if len(files) > 0 {
		g, err := loadGroup(dir, files)
		if err != nil {
			return nil, err
		}
		return []group{g}, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fault.Wrap(fault.StageCLI, fault.ReasonIO, 0, err)
	}
	var out []group
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		sub := filepath.Join(dir, e.Name())
		subFiles, err := listInputs(sub)
		if err != nil {
			return nil, err
		}
		if len(subFiles) == 0 {
			continue
		}
		g, err := loadGroup(sub, subFiles)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

// loadGroup parses each file in a group, isolating unusable files.
func loadGroup(dir string, files []string) (group, error) {
	g := group{name: filepath.Base(dir)}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			return g, fault.Wrap(fault.StageCLI, fault.ReasonIO, 0, err)
		}
		seg, err := fragment.Parse(data)
		if err != nil {
			// The file is unusable on its own; keep the fault and continue
			// with its siblings.
			g.fatal = append(g.fatal, err)
			continue
		}
		ix, err := fragment.BuildIndex(seg)
		if err != nil {
			g.fatal = append(g.fatal, err)
			continue
		}
		videoID := firstVideoTrack(seg)
		anchors, err := readAnchors(dir, path, ix, videoID)
		if err != nil {
			return g, err
		}
		g.inputs = append(g.inputs, manifest.Input{
			Name:              strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)),
			Data:              data,
			Segment:           seg,
			Anchors:           anchors,
			AnchorToleranceNS: 1_000_000,
		})
	}
	return g, nil
}

// listInputs returns the .mp4 files in dir, sorted for determinism.
func listInputs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fault.Wrap(fault.StageCLI, fault.ReasonIO, 0, err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".mp4") {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(files)
	return files, nil
}

// firstVideoTrack returns the id of the first video track, or 0.
func firstVideoTrack(seg *fragment.Segment) uint32 {
	for _, tr := range seg.Init.Tracks {
		if tr.Handler == "vide" {
			return tr.TrackID
		}
	}
	return 0
}

// readAnchors loads RTP anchor packets that sit beside an input file and
// attaches each anchor to the fMP4 decode time of the fragment it marks.
func readAnchors(dir, path string, ix *fragment.Index, trackID uint32) ([]align.Anchor, error) {
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	anchorPath := filepath.Join(dir, base+".rtp")
	data, err := os.ReadFile(anchorPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fault.Wrap(fault.StageCLI, fault.ReasonIO, 0, err)
	}
	// The anchor file is a length-prefixed sequence of RTP packets so that
	// several anchors can be stored without an RTP length field.
	var anchors []align.Anchor
	rest := data
	for attempt := 0; len(rest) > 0 && attempt < 1024; attempt++ {
		if len(rest) < 4 {
			return nil, fault.New(fault.StageCLI, fault.ReasonAnchorMismatch, 0,
				"anchor file has a truncated record header")
		}
		n := int(binary.BigEndian.Uint32(rest[:4]))
		if n <= 0 || 4+n > len(rest) {
			return nil, fault.New(fault.StageCLI, fault.ReasonAnchorMismatch, 0,
				"anchor record length %d is outside the file", n)
		}
		pkt, err := align.ParseRTP(rest[4 : 4+n])
		if err != nil {
			return nil, err
		}
		// Anchor i marks the first video sample of fragment i. The claimed
		// media time is the fMP4 decode time, so an RTP drift shows up as a
		// delta rather than being hidden by the RTP timestamp itself.
		mediaNS, ok := ix.FragmentStartNS(int(pkt.SequenceNumber)-1, trackID)
		if !ok {
			rest = rest[4+n:]
			continue
		}
		// The packet's RTP timestamp is left exactly as written by the
		// generator. The checker compares the RTP-derived time with the fMP4
		// decode time, so a drift between the two is reported rather than
		// hidden; the fMP4 time is never replaced by the RTP time.
		anchors = append(anchors, align.AnchorFromRTP(pkt, mediaNS, 90_000))
		rest = rest[4+n:]
	}
	return anchors, nil
}

// runVerify recomputes metrics and writes verify.json.
func runVerify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	in := fs.String("in", "", "input directory")
	out := fs.String("out", "", "result directory")
	if err := fs.Parse(args); err != nil {
		return exitError
	}
	if *in == "" || *out == "" {
		return fail(fault.New(fault.StageCLI, fault.ReasonInvalidArgument, 0, "--in and --out are required"))
	}
	groups, partial, err := process(*in)
	if err != nil {
		return fail(err)
	}
	exp, err := verify.ReadExpected(*in)
	if err != nil {
		return fail(err)
	}
	report, err := verify.Run(groups, exp)
	if err != nil {
		return fail(err)
	}
	if err := writeVerify(filepath.Join(*out, "verify.json"), report); err != nil {
		return fail(err)
	}
	for _, g := range report.Groups {
		fmt.Printf("group=%s roundtrip_rate=%.4f keyframe_hit_rate=%.4f segment_sha256_match=%.4f alignment_max_ticks=%d recovered_fragments=%d\n",
			g.Group, g.RoundtripRate, g.KeyframeHitRate, g.SegmentSHA256Match, g.AlignmentMaxTicks, g.RecoveredFragments)
	}
	fmt.Printf("roundtrip_rate=%.4f\n", report.RoundtripRate)
	fmt.Printf("keyframe_hit_rate=%.4f\n", report.KeyframeHitRate)
	fmt.Printf("segment_sha256_match=%.4f\n", report.SegmentSHA256Match)
	fmt.Printf("alignment_max_ticks=%d\n", report.AlignmentMaxTicks)
	fmt.Printf("recovered_fragments=%d\n", report.RecoveredFragments)
	if !report.OK {
		for _, f := range report.Failures {
			fmt.Fprintln(os.Stderr, "verify:", f)
		}
		return exitError
	}
	if partial {
		return exitPartial
	}
	return exitOK
}
