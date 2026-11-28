package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"mediacross/internal/clock"
	"mediacross/internal/fixture"
	"mediacross/internal/report"
	"mediacross/internal/task"
)

func TestNormalCaseMeetsDocumentedExpectations(t *testing.T) {
	out, err := RunCase("normal", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !out.Passed || ExitCodeFor(out) != ExitOK {
		t.Fatalf("normal did not pass: note=%q err=%v", out.Note, out.Result.Err)
	}
	sum := out.Result.Summary
	if len(sum.Tracks) != 3 {
		t.Fatalf("tracks = %d, want 3", len(sum.Tracks))
	}
	if len(sum.Samples) != 12 {
		t.Fatalf("samples = %d, want 12", len(sum.Samples))
	}
	if sum.ErrorCount() != 0 {
		t.Fatalf("errors = %d", sum.ErrorCount())
	}
	for _, s := range sum.Samples {
		if s.ByteDelta != 0 {
			t.Fatalf("byte delta = %d for %+v", s.ByteDelta, s)
		}
		if len(s.SHA256) != 64 {
			t.Fatalf("sample hash is %d chars", len(s.SHA256))
		}
	}
	// Writing at the common timescale makes every duration exactly
	// representable, so the measured error must be exactly zero, not merely
	// within one microsecond.
	if !out.Result.Verification.DurationErr.IsZero() {
		t.Fatalf("duration error %s, want 0", out.Result.Verification.DurationErr)
	}
	if len(sum.Digest()) != 64 {
		t.Fatalf("digest is %d chars", len(sum.Digest()))
	}
}

func TestDamagedCaseLocatesTruncation(t *testing.T) {
	out, err := RunCase("damaged", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !out.Passed || ExitCodeFor(out) != ExitOK {
		t.Fatalf("damaged did not pass: %q", out.Note)
	}
	sum := out.Result.Summary
	if sum.ErrorCount() == 0 {
		t.Fatal("damaged case must record at least one fault")
	}
	f := sum.Faults[0]
	if f.Class != string(report.ClassTruncated) || f.Offset <= 0 {
		t.Fatalf("fault = %+v, want truncated with a location", f)
	}
}

func TestBoundaryCaseRepairsWrapAndListsCorrections(t *testing.T) {
	out, err := RunCase("boundary", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !out.Passed {
		t.Fatalf("boundary did not pass: %q", out.Note)
	}
	corrected := 0
	repaired := 0
	prevOut := int64(-1)
	for _, s := range out.Result.Summary.Samples {
		// Provenance in the source timescale must add up exactly.
		if s.PTSFixed+s.CorrectionTicks < 0 {
			t.Fatalf("corrected source ticks went negative at %+v", s)
		}
		if s.CorrectionTicks != 0 {
			corrected++
		}
		// A wrapped sample's raw value sits in the last period, so unwrapping
		// raises it by at least half a modulus.
		if s.PTSFixed != s.PTSRaw {
			repaired++
			if s.PTSFixed < s.PTSRaw+int64(1)<<31 {
				t.Fatalf("wrap repair must raise the value by a modulus period: raw=%d fixed=%d", s.PTSRaw, s.PTSFixed)
			}
		}
		// output_ticks is the corrected source value converted to the output
		// timescale (720000 here, an exact multiple of every source rate).
		correctedTicks := s.PTSFixed + s.CorrectionTicks
		wantOut := correctedTicks * 720000 / int64(s.SourceTimescale)
		if s.OutputTicks != wantOut {
			t.Fatalf("output_ticks=%d, want %d (corrected %d at rate %d)", s.OutputTicks, wantOut, correctedTicks, s.SourceTimescale)
		}
		if s.OutputTicks <= prevOut {
			t.Fatalf("timeline is not strictly increasing at %+v", s)
		}
		prevOut = s.OutputTicks
	}
	if corrected == 0 {
		t.Fatal("boundary case applied no switch corrections")
	}
	if repaired == 0 {
		t.Fatal("boundary case repaired no wrapped timestamps")
	}
}

func TestRecoverCaseIdempotentAndReportsBlocking(t *testing.T) {
	out, err := RunCase("recover", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !out.Passed || ExitCodeFor(out) != ExitOK {
		t.Fatalf("recover did not pass: %q", out.Note)
	}
	if out.Result.Verification == nil {
		t.Fatal("recovered output was not verified")
	}
}

func TestCaseDigestsAreStableAcrossRuns(t *testing.T) {
	for _, name := range CaseNames {
		a, err := RunCase(name, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		b, err := RunCase(name, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		da := a.Result.Summary.Digest()
		db := b.Result.Summary.Digest()
		if da != db {
			t.Fatalf("case %s digest is not stable: %s vs %s", name, da, db)
		}
		if len(da) != 64 {
			t.Fatalf("case %s digest is %d chars", name, len(da))
		}
	}
}

func TestMappingIgnoresTrackOrderAndUndeclaredTracks(t *testing.T) {
	// Declare only tracks 3 and 1, in that order, and prove the audio track 2
	// in the container is ignored rather than misbound.
	dir := t.TempDir()
	path, err := WriteFixtures(dir, "x.mp4", fixture.MP4Normal())
	if err != nil {
		t.Fatal(err)
	}
	m := &Manifest{
		Case:    "order",
		Sources: []SourceDecl{{ID: "s", Format: "mp4", Node: "n"}},
		Tracks: []TrackDecl{
			{Source: "s", TrackID: 3, TargetID: 7, Kind: "video", Order: 0},
			{Source: "s", TrackID: 1, TargetID: 8, Kind: "video", Order: 1},
		},
	}
	res, err := Execute(Request{Manifest: m, Paths: map[string]string{"s": path},
		OutDir: dir, OutputName: "o.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Summary.Tracks) != 2 {
		t.Fatalf("tracks = %d, want 2", len(res.Summary.Tracks))
	}
	for _, tr := range res.Summary.Tracks {
		if tr.ID == 7 && tr.Codec != "hvc1" {
			t.Fatalf("target 7 bound %s, want hvc1", tr.Codec)
		}
		if tr.ID == 8 && tr.Codec != "avc1" {
			t.Fatalf("target 8 bound %s, want avc1", tr.Codec)
		}
	}
}

func TestUndeclaredCodecIsRejectedWithLocation(t *testing.T) {
	dir := t.TempDir()
	path, err := WriteFixtures(dir, "x.mp4", fixture.MP4Normal())
	if err != nil {
		t.Fatal(err)
	}
	m := &Manifest{
		Case:    "badcodec",
		Sources: []SourceDecl{{ID: "s", Format: "mp4", Node: "n"}},
		Tracks: []TrackDecl{
			{Source: "s", TrackID: 1, TargetID: 1, Kind: "video", Codec: "av01"},
		},
	}
	res, err := Execute(Request{Manifest: m, Paths: map[string]string{"s": path},
		OutDir: dir, OutputName: "o.mp4"})
	if err == nil {
		t.Fatal("expected undeclared codec rejection")
	}
	f := report.AsFault(err)
	if f == nil || f.Class != report.ClassUndeclaredCodec || f.Track != 1 {
		t.Fatalf("fault = %v", err)
	}
	_ = res
}

func TestMissingDeclaredTrackIsLocated(t *testing.T) {
	dir := t.TempDir()
	path, err := WriteFixtures(dir, "x.mp4", fixture.MP4Normal())
	if err != nil {
		t.Fatal(err)
	}
	m := NormalManifest()
	m.Tracks = append(m.Tracks, TrackDecl{Source: "cam-a", TrackID: 42, TargetID: 42, Kind: "video"})
	res, err := Execute(Request{Manifest: m, Paths: map[string]string{"cam-a": path},
		OutDir: dir, OutputName: "o.mp4"})
	if err == nil {
		t.Fatal("expected missing track rejection")
	}
	f := report.AsFault(err)
	if f == nil || f.Class != report.ClassMissingTrack || f.Track != 42 {
		t.Fatalf("fault = %v", err)
	}
	// A failed report still lists the mappings that completed.
	if len(res.Mappings) == 0 {
		t.Fatal("failed report dropped completed mappings")
	}
}

func TestManifestValidationRejectsUnsupportedFormat(t *testing.T) {
	m := &Manifest{
		Sources: []SourceDecl{{ID: "s", Format: "mkv", Node: "n"}},
		Tracks:  []TrackDecl{{Source: "s", TrackID: 1, TargetID: 1, Kind: "video"}},
	}
	_, err := ParseManifest([]byte(`{"sources":[{"id":"s","format":"mkv","node":"n"}],"tracks":[{"source":"s","track_id":1,"target_id":1,"kind":"video"}]}`))
	if err == nil {
		t.Fatal("mkv must be rejected")
	}
	if f := report.AsFault(err); f == nil || f.Class != report.ClassUnsupportedFormat {
		t.Fatalf("fault = %v", err)
	}
	if err := m.Validate(); err == nil {
		t.Fatal("direct validation must also reject")
	}
}

func TestTSAndRTPInputsFlowThroughPipeline(t *testing.T) {
	dir := t.TempDir()
	paths, err := WriteStreamFixtures(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := &Manifest{
		Case: "streams",
		Sources: []SourceDecl{
			{ID: "ts", Format: "ts", Node: "n1"},
			{ID: "rtp", Format: "rtp+ts", Node: "n2"},
		},
		Tracks: []TrackDecl{
			{Source: "ts", TrackID: 0x0100, TargetID: 1, Kind: "video"},
			{Source: "rtp", TrackID: 0xCAFEBABE, TargetID: 2, Kind: "video"},
		},
	}
	res, err := Execute(Request{Manifest: m, Paths: paths, OutDir: dir, OutputName: "s.mp4"})
	if err != nil {
		t.Fatalf("stream pipeline: %v (%v)", err, res.Err)
	}
	if len(res.Summary.Tracks) != 2 {
		t.Fatalf("tracks = %d", len(res.Summary.Tracks))
	}
	if res.Verification == nil {
		t.Fatal("stream output not verified")
	}
}

func TestRecoveryIsObservableThroughTaskRun(t *testing.T) {
	dir := t.TempDir()
	a, _ := WriteFixtures(dir, "a.mp4", fixture.MP4Normal())
	bad, _ := WriteFixtures(dir, "b-bad.rtp", fixture.RTPOtherSSRC())
	good, _ := WriteFixtures(dir, "b-good.rtp", fixture.RTPWrapped())
	m := RecoverManifest()
	ledger := task.NewMemoryLedger()
	first, err := Execute(Request{Manifest: m, Paths: map[string]string{"cam-a": a, "cam-b": bad},
		OutDir: dir, OutputName: "r.mp4", Ledger: ledger})
	if err == nil {
		t.Fatal("broken source must fail")
	}
	if first.Run == nil || first.Run.FirstBlocked == nil {
		t.Fatal("first failure did not report a blocked node")
	}
	second, err := Execute(Request{Manifest: m, Paths: map[string]string{"cam-a": a, "cam-b": good},
		OutDir: dir, OutputName: "r.mp4", Ledger: ledger})
	if err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	// Four video samples from cam-a plus six RTP samples from cam-b.
	if len(second.Summary.Samples) != 10 {
		t.Fatalf("recovered samples = %d, want 10", len(second.Summary.Samples))
	}
	third, err := Execute(Request{Manifest: m, Paths: map[string]string{"cam-a": a, "cam-b": good},
		OutDir: dir, OutputName: "r.mp4", Ledger: ledger})
	if err != nil {
		t.Fatal(err)
	}
	if third.Summary.Digest() != second.Summary.Digest() {
		t.Fatal("replay digest differs")
	}
}

func oneMicro() clock.Rational { return clock.OneMicrosecond() }

var _ = os.Getenv
var _ = filepath.Join
