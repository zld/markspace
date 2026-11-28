package fixture

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mediasync/internal/bitstream"
	"mediasync/internal/mp4probe"
)

func TestGenerateDeterministic(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	spec := DefaultSpec(17)
	ma, err := Generate(a, spec)
	if err != nil {
		t.Fatal(err)
	}
	mb, err := Generate(b, spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(ma.Assets) != len(mb.Assets) {
		t.Fatalf("asset counts differ: %d vs %d", len(ma.Assets), len(mb.Assets))
	}
	for i := range ma.Assets {
		if ma.Assets[i] != mb.Assets[i] {
			t.Fatalf("asset %d differs between runs: %+v vs %+v", i, ma.Assets[i], mb.Assets[i])
		}
	}
	if ma.VideoBytes <= 0 || ma.PCMBytes <= 0 || len(ma.Dialogue) != 3 || len(ma.Sounds) != 3 {
		t.Fatalf("manifest incomplete: %+v", ma)
	}
}

func TestGeneratedAssetsParse(t *testing.T) {
	dir := t.TempDir()
	m, err := Generate(dir, DefaultSpec(17))
	if err != nil {
		t.Fatal(err)
	}
	video, _ := os.ReadFile(filepath.Join(dir, VideoFile))
	res, _ := bitstream.Scan(bitstream.CodecH264, video, m.VideoBytes)
	if res.Frames != m.Frames || res.Keyframes != m.Frames/m.KeyInterval {
		t.Fatalf("scan frames=%d keys=%d", res.Frames, res.Keyframes)
	}
	if res.Faults.HasErrors() {
		t.Fatalf("clean asset has faults: %+v", res.Faults.Faults)
	}

	mp4Data, _ := os.ReadFile(filepath.Join(dir, MP4File))
	f, _ := os.Open(filepath.Join(dir, MP4File))
	defer f.Close()
	probe, prep := mp4probe.Probe(f)
	if prep.HasErrors() {
		t.Fatalf("mp4 probe faults: %+v", prep.Faults)
	}
	if probe.MajorBrand != "isom" || probe.Timescale != 1000 || len(probe.Tracks) != 1 {
		t.Fatalf("probe = %+v", probe)
	}
	tr := probe.Tracks[0]
	if tr.ID != 1 || tr.Kind != "video" || tr.Samples != m.Frames || tr.Timescale.Num != VideoTicksPerSecond {
		t.Fatalf("track = %+v", tr)
	}
	if len(tr.SyncSamples) != m.Frames/m.KeyInterval {
		t.Fatalf("sync samples = %v", tr.SyncSamples)
	}
	if len(mp4Data) == 0 {
		t.Fatal("empty mp4")
	}
}

func TestCorruptions(t *testing.T) {
	dir := t.TempDir()
	spec := DefaultSpec(17)
	if _, err := Generate(dir, spec); err != nil {
		t.Fatal(err)
	}
	applied, err := Corrupt(dir, []string{CorruptTruncate, CorruptIndexDuplicate, CorruptSubtitleOffset})
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 3 {
		t.Fatalf("applied = %v", applied)
	}
	// Idempotent: applying again changes nothing.
	before, _ := os.ReadFile(filepath.Join(dir, SubtitleFile))
	if _, err := Corrupt(dir, []string{CorruptIndexDuplicate, CorruptSubtitleOffset}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, SubtitleFile))
	if string(before) != string(after) {
		t.Fatal("subtitle corruption is not idempotent")
	}
	idx, _ := os.ReadFile(filepath.Join(dir, IndexFile))
	if !strings.Contains(string(idx), "# duplicate injected") {
		t.Fatal("duplicate marker missing")
	}
	if _, err := ParseCorruptions("bogus"); err == nil {
		t.Fatal("unknown corruption accepted")
	}
	if names, err := ParseCorruptions(" truncate , subtitle-offset "); err != nil || len(names) != 2 {
		t.Fatalf("parse = %v %v", names, err)
	}
	if _, err := ParseCorruptions("truncate,truncate"); err == nil {
		t.Fatal("duplicate corruption accepted")
	}
}

func TestBuildPCMFiniteAndAudible(t *testing.T) {
	spec := DefaultSpec(17)
	pcm := BuildPCM(spec)
	if len(pcm) != spec.SampleRate*spec.Seconds*spec.Channels*2 {
		t.Fatalf("pcm size = %d", len(pcm))
	}
	seen := false
	for i := 0; i < len(pcm); i += 2 {
		if pcm[i] != 0 || pcm[i+1] != 0 {
			seen = true
			break
		}
	}
	if !seen {
		t.Fatal("generated PCM is silent")
	}
}
