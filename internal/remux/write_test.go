package remux_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"mediarc/internal/demux"
	"mediarc/internal/fixture"
	"mediarc/internal/media"
	"mediarc/internal/remux"
	"mediarc/internal/timeline"
)

func buildAndMap(t *testing.T, seed uint64) (*demux.Container, *timeline.Mapping) {
	t.Helper()
	spec := fixture.MP4Spec{
		Brand: "isom", MovieTime: 1000,
		Tracks: []fixture.TrackSpec{
			{Handler: "vide", Codec4CC: "msyn", Timescale: 1000, Samples: 12, SampleLen: 24, KeyEvery: 4},
			{Handler: "soun", Codec4CC: "syna", Timescale: 8000, Samples: 8, SampleLen: 16},
		},
	}
	res, err := fixture.BuildMP4(spec, seed)
	if err != nil {
		t.Fatal(err)
	}
	inPath := filepath.Join(t.TempDir(), "in.mp4")
	if err := os.WriteFile(inPath, res.Data, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := demux.ParseMP4(inPath)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	m, err := timeline.MapContainer(c)
	if err != nil {
		t.Fatalf("map: %v", err)
	}
	return c, m
}

func TestRemuxRoundTripSampleBytesIdentical(t *testing.T) {
	c, m := buildAndMap(t, 17)
	outPath := filepath.Join(t.TempDir(), "out.mp4")
	res, err := remux.Write(outPath, c, m)
	if err != nil {
		t.Fatalf("remux: %v", err)
	}
	if res.SampleCount != c.SampleCount() {
		t.Fatalf("written samples=%d want %d", res.SampleCount, c.SampleCount())
	}

	// Reparse the output and compare every sample payload byte-for-byte.
	out, err := demux.ParseMP4(outPath)
	if err != nil {
		t.Fatalf("reparse output: %v", err)
	}
	if out.SampleCount() != c.SampleCount() {
		t.Fatalf("output sample count %d want %d", out.SampleCount(), c.SampleCount())
	}
	for ti, srcTrack := range c.Tracks {
		dstTrack := out.Tracks[ti]
		if dstTrack.TrackID != srcTrack.TrackID {
			t.Fatalf("track id not stable: %d -> %d", srcTrack.TrackID, dstTrack.TrackID)
		}
		if !bytes.Equal(dstTrack.CodecConfig, srcTrack.CodecConfig) {
			t.Fatalf("track %d codec config changed", srcTrack.TrackID)
		}
		if len(dstTrack.Samples) != len(srcTrack.Samples) {
			t.Fatalf("track %d sample count differs", srcTrack.TrackID)
		}
		for i := range srcTrack.Samples {
			if !bytes.Equal(dstTrack.Samples[i].Payload, srcTrack.Samples[i].Payload) {
				t.Fatalf("track %d sample %d payload altered (re-encoded?)",
					srcTrack.TrackID, i)
			}
			if dstTrack.Samples[i].Duration != srcTrack.Samples[i].Duration {
				t.Fatalf("track %d sample %d duration changed", srcTrack.TrackID, i)
			}
		}
	}
}

func TestRemuxFailsWhenCodecConfigUnmaintainable(t *testing.T) {
	c, m := buildAndMap(t, 17)
	// Wipe the source codec config: lossless preservation is now impossible.
	c.Tracks[0].CodecConfig = nil
	outPath := filepath.Join(t.TempDir(), "out.mp4")
	_, err := remux.Write(outPath, c, m)
	me := media.AsError(err)
	if me == nil || me.Code != media.CodeConfigMismatch || me.Stage != media.StageRemux {
		t.Fatalf("expected CODEC_CONFIG_UNMAINTAINABLE, got %v", err)
	}
	if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
		t.Fatal("no output file should be written on failure")
	}
}

func TestRemuxRejectsBadPath(t *testing.T) {
	c, m := buildAndMap(t, 17)
	if _, err := remux.Write("", c, m); media.AsError(err) == nil {
		t.Fatal("expected failure for empty output path")
	}
}

func TestRemuxRejectsTrackMismatch(t *testing.T) {
	c, m := buildAndMap(t, 17)
	// Point a mapping at a non-existent source track.
	m.Tracks[0].SourceTrack = 999
	outPath := filepath.Join(t.TempDir(), "out.mp4")
	if _, err := remux.Write(outPath, c, m); media.AsError(err) == nil {
		t.Fatal("expected config mismatch for unknown source track")
	}
}

func TestRemuxDeterministicAcrossRuns(t *testing.T) {
	c1, m1 := buildAndMap(t, 17)
	c2, m2 := buildAndMap(t, 17)
	p1 := filepath.Join(t.TempDir(), "a.mp4")
	p2 := filepath.Join(t.TempDir(), "b.mp4")
	if _, err := remux.Write(p1, c1, m1); err != nil {
		t.Fatal(err)
	}
	if _, err := remux.Write(p2, c2, m2); err != nil {
		t.Fatal(err)
	}
	b1, _ := os.ReadFile(p1)
	b2, _ := os.ReadFile(p2)
	if !bytes.Equal(b1, b2) {
		t.Fatal("remux output not deterministic for identical input")
	}
}
