// Command mediad is the terminal acceptance adapter for the media kernel.
// It exposes three subcommands:
//
//	mediad fixture --out <dir>            generate deterministic fixtures
//	mediad inspect --in <file>            demux and print a full audit report
//	mediad remux --in <file> --map <json> --out <dir> [--crash after-publish]
//
// Exit codes: 0 success, 2 input/validation fault, 75 injected crash.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"mediakernel/internal/fixture"
	"mediakernel/internal/model"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "fixture":
		err = cmdFixture(os.Args[2:])
	case "inspect":
		err = cmdInspect(os.Args[2:])
	case "remux":
		err = cmdRemux(os.Args[2:])
	case "-h", "--help", "help":
		usage()
		return
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		emitError(err)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `mediad - local MP4/MOV media kernel adapter

usage:
  mediad fixture --out <dir>
  mediad inspect --in <file>
  mediad remux --in <file> --map <map.json> --out <dir> [--crash after-publish]
`)
}

func cmdFixture(args []string) error {
	fs := flag.NewFlagSet("fixture", flag.ContinueOnError)
	out := fs.String("out", "", "output directory for fixtures")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return model.NewFault(model.CodeBadBox, model.StageRead, 0, "fixture requires --out")
	}
	spec, paths, err := fixture.Generate(*out)
	if err != nil {
		return model.NewFault(model.CodeIO, model.StageRead, 0, "generate: %v", err)
	}
	fmt.Printf("fixture_dir=%s\n", *out)
	for _, name := range []string{fixture.GoodFile, fixture.TruncatedFile, fixture.BadTableFile, fixture.MapFile} {
		fmt.Printf("artifact=%s path=%s\n", name, paths[name])
	}
	for _, r := range spec.Rules {
		fmt.Printf("map source_track=%d -> target_track=%d media=%s codec=%s\n",
			r.SourceTrackID, r.TargetTrackID, r.MediaType, r.Codec)
	}
	fmt.Printf("samples_per_track=%d target_timescale=%d\n",
		fixture.SamplesPerTrack, spec.TargetTimescale)
	return nil
}

func cmdInspect(args []string) error {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	in := fs.String("in", "", "input MP4/MOV file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *in == "" {
		return model.NewFault(model.CodeBadBox, model.StageInspect, 0, "inspect requires --in")
	}
	tracks, sum, err := model.Demux(*in)
	if err != nil {
		return err
	}
	printSummary(*sum)
	for _, t := range tracks {
		fmt.Printf("track source_track=%d media=%s codec=%s timescale=%d samples=%d duration_ticks=%d\n",
			t.TrackID, t.MediaType, t.Codec.Codec, t.Timescale, len(t.Samples), t.DurationTicks())
		for _, s := range t.Samples {
			fmt.Printf("  sample track=%d index=%d dts=%d pts=%d dur=%d in_bytes=%d offset=%d sha256=%s sync=%t\n",
				t.TrackID, s.Index, s.DTS, s.DTS+s.PTSOffset, s.Duration, s.Size, s.DataOffset,
				s.PayloadSHA256, s.IsSync)
		}
	}
	return nil
}

func cmdRemux(args []string) error {
	fs := flag.NewFlagSet("remux", flag.ContinueOnError)
	in := fs.String("in", "", "input MP4/MOV file")
	mapPath := fs.String("map", "", "mapping JSON document")
	out := fs.String("out", "", "output directory")
	crash := fs.String("crash", "", "optional fault point: after-publish")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *in == "" || *mapPath == "" || *out == "" {
		return model.NewFault(model.CodeBadBox, model.StageMapping, 0,
			"remux requires --in, --map and --out")
	}
	spec, err := model.LoadMapping(*mapPath)
	if err != nil {
		return err
	}
	pipe := &model.Pipeline{
		OutDir:     *out,
		CrashPoint: *crash,
		RTP:        model.RTPConfig{SSRC: 0x4D4B4552, PayloadType: 96, ClockRate: spec.TargetTimescale},
	}
	rep, err := pipe.Run(*in, spec)
	if err != nil {
		return err
	}
	printReport(rep)
	return nil
}

func printSummary(sum model.SourceSummary) {
	fmt.Printf("source_sha256=%s size=%d tracks=%d\n", sum.FileSHA256, sum.Size, len(sum.Tracks))
	for _, ts := range sum.Tracks {
		fmt.Printf("source_track id=%d media=%s codec=%s timescale=%d samples=%d digest=%s\n",
			ts.TrackID, ts.MediaType, ts.Codec, ts.Timescale, ts.Samples, ts.Digest)
	}
}

func printReport(rep *model.RunReport) {
	fmt.Printf("recovered=%t reused=%t published=%d tracks=%d samples=%d time_error_ticks=%d byte_error=%d\n",
		rep.Recovered, rep.Reused, rep.Published, rep.Tracks, rep.Samples,
		rep.TimeError, rep.ByteError)
	fmt.Printf("source_sha256=%s\nderived_key=%s\noutput_sha256=%s\noutput_path=%s\n",
		rep.SourceSHA, rep.DerivedKey, rep.OutputSHA, rep.OutputPath)
	if rep.Manifest != nil {
		for _, tr := range rep.Manifest.Tracks {
			fmt.Printf("map source_track=%d -> target_track=%d media=%s codec=%s src_ts=%d dst_ts=%d samples=%d\n",
				tr.SourceTrackID, tr.TargetTrackID, tr.MediaType, tr.Codec,
				tr.SourceTimescale, tr.TargetTimescale, tr.Samples)
		}
		for _, s := range rep.Manifest.Samples {
			fmt.Printf("sample source_track=%d target_track=%d index=%d src_dts=%d dst_dts=%d src_pts=%d dst_pts=%d in_bytes=%d out_bytes=%d time_err=%d byte_err=%d sha256=%s\n",
				s.SourceTrackID, s.TargetTrackID, s.Index,
				s.SourceDTS, s.TargetDTS, s.SourcePTS, s.TargetPTS,
				s.InputBytes, s.OutputBytes, s.TimeErrorTicks, s.ByteError, s.SampleSHA256)
		}
	}
	if len(rep.RTPRecords) > 0 {
		if b, err := json.Marshal(rep.RTPRecords); err == nil {
			fmt.Printf("rtp_records=%s\n", string(b))
		}
	}
}

// emitError maps kernel faults to the documented exit codes and prints the
// stable code, stage and input offset for operator verification.
func emitError(err error) {
	if model.IsCrash(err) {
		fmt.Fprintf(os.Stderr, "crash stage=%s\n", model.CrashStage(err))
		os.Exit(model.ExitTempFail) // 75
	}
	if f := model.AsFault(err); f != nil {
		fmt.Fprintf(os.Stderr, "error code=%s stage=%s offset=%d track=%d: %s\n",
			f.Code, f.Stage, f.Offset, f.TrackID, f.Message)
		os.Exit(2)
	}
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	os.Exit(2)
}
