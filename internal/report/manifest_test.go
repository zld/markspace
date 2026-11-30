package report_test

import (
	"bytes"
	"strings"
	"testing"

	"mediarc/internal/report"
)

func TestManifestDigestStableAcrossOrderAndPaths(t *testing.T) {
	build := func(srcPath string) *report.Manifest {
		m := &report.Manifest{SourceFile: srcPath, OutputFile: srcPath + "/out.mp4", MovieScale: 1000,
			InputSHA256: "abc", OutputSHA256: "def"}
		m.Tracks = []report.TrackSummary{
			{TrackID: 2, Kind: "audio", CodecType: "syna", SampleCount: 1, Timescale: 2000},
			{TrackID: 1, Kind: "video", CodecType: "msyn", SampleCount: 2, Timescale: 1000},
		}
		// Insert items in reverse to prove canonical sorting.
		m.AddItem(report.ItemRecord{SourceTrack: 1, SourceSampleStart: 1, SourceSampleEnd: 2,
			TargetTrack: 1, SampleSHA256: "h2"})
		m.AddItem(report.ItemRecord{SourceTrack: 1, SourceSampleStart: 0, SourceSampleEnd: 1,
			TargetTrack: 1, SampleSHA256: "h1"})
		m.AddItem(report.ItemRecord{SourceTrack: 2, SourceSampleStart: 0, SourceSampleEnd: 1,
			TargetTrack: 2, TimeDeltaTicks: 5, ByteDelta: 7, SampleSHA256: "h3"})
		m.Digest()
		return m
	}

	m1 := build("/tmp/run-a/input.mp4")
	m2 := build("/var/folders/elsewhere/input.mp4") // different absolute paths
	if m1.ManifestSHA != m2.ManifestSHA {
		t.Fatalf("digest must be path-independent: %s != %s", m1.ManifestSHA, m2.ManifestSHA)
	}
	if m1.MaxTimeDeltaTicks != 5 || m1.MaxByteDelta != 7 {
		t.Fatalf("max deltas wrong: time=%d byte=%d", m1.MaxTimeDeltaTicks, m1.MaxByteDelta)
	}

	// A logical content change must change the digest.
	m3 := build("/tmp/run-a/input.mp4")
	m3.Items[0].SampleSHA256 = "changed"
	if m3.Digest() == m1.ManifestSHA {
		t.Fatal("content change did not alter digest")
	}

	// Text report contains the required acceptance fields.
	var buf bytes.Buffer
	if err := m1.WriteText(&buf); err != nil {
		t.Fatal(err)
	}
	text := buf.String()
	for _, want := range []string{"manifest_sha256=", "max_time_delta_ticks=", "max_byte_delta=", "map ", "track "} {
		if !strings.Contains(text, want) {
			t.Fatalf("report missing %q", want)
		}
	}
}

func TestFailureFromMedia(t *testing.T) {
	f := report.FailureFromMedia(errStub{}, false)
	if f.Stage != "unknown" || f.Rejected != true {
		t.Fatalf("non-media error handling wrong: %+v", f)
	}
}

type errStub struct{}

func (errStub) Error() string { return "plain" }
