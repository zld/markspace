package model_test

import (
	"path/filepath"
	"testing"

	"mediakernel/internal/fixture"
	"mediakernel/internal/model"
)

func generateFixtures(t *testing.T) map[string]string {
	t.Helper()
	dir := t.TempDir()
	_, paths, err := fixture.Generate(dir)
	if err != nil {
		t.Fatalf("fixture generation failed: %v", err)
	}
	return paths
}

func TestDemuxGoodFile(t *testing.T) {
	paths := generateFixtures(t)
	tracks, sum, err := model.Demux(paths[fixture.GoodFile])
	if err != nil {
		t.Fatalf("demux failed: %+v", err)
	}
	if len(tracks) != 2 {
		t.Fatalf("want 2 tracks, got %d", len(tracks))
	}
	if len(sum.Tracks) != 2 || len(sum.FileSHA256) != 64 {
		t.Fatalf("bad source summary: %+v", sum)
	}

	video := tracks[0]
	if video.TrackID != 1 || video.MediaType != model.MediaVideo || video.Timescale != 90000 {
		t.Fatalf("bad video track: %+v", video)
	}
	if video.Codec.Codec != model.CodecAVC1 || len(video.Codec.RawEntry) == 0 ||
		video.Codec.ConfigType != "avcC" || video.Codec.Width != 64 || video.Codec.Height != 48 {
		t.Fatalf("bad video codec config: %+v", video.Codec)
	}
	if len(video.Samples) != fixture.SamplesPerTrack {
		t.Fatalf("want %d video samples, got %d", fixture.SamplesPerTrack, len(video.Samples))
	}
	// negative composition offset preserved
	if video.Samples[1].PTSOffset != -1000 {
		t.Fatalf("negative ctts lost: %d", video.Samples[1].PTSOffset)
	}
	// DTS progression and durations
	for i, s := range video.Samples {
		if s.DTS != int64(i)*3000 || s.Duration != 3000 {
			t.Fatalf("video sample %d bad timing dts=%d dur=%d", i, s.DTS, s.Duration)
		}
		if s.PayloadSHA256 == "" || s.Size == 0 || s.DataOffset <= 0 {
			t.Fatalf("video sample %d missing payload metadata: %+v", i, s)
		}
	}
	if video.Samples[0].IsSync != true || video.Samples[1].IsSync != false {
		t.Fatalf("stss sync flags wrong: %+v", video.Samples)
	}

	audio := tracks[1]
	if audio.TrackID != 2 || audio.MediaType != model.MediaAudio || audio.Timescale != 48000 {
		t.Fatalf("bad audio track: %+v", audio)
	}
	if audio.Codec.AudioChannels != 2 || audio.Codec.AudioSampleRate != 48000 ||
		audio.Codec.ConfigType != "esds" {
		t.Fatalf("bad audio config: %+v", audio.Codec)
	}
	for _, s := range audio.Samples {
		if !s.IsSync {
			t.Fatal("audio samples must all be sync")
		}
	}

	// determinism: re-demux yields identical summary
	_, sum2, err := model.Demux(paths[fixture.GoodFile])
	if err != nil {
		t.Fatal(err)
	}
	if sum2.FileSHA256 != sum.FileSHA256 ||
		sum2.Tracks[0].Digest != sum.Tracks[0].Digest {
		t.Fatal("re-demux must produce identical digests")
	}
}

func TestDemuxSampleHashMatchesFixture(t *testing.T) {
	paths := generateFixtures(t)
	tracks, _, err := model.Demux(paths[fixture.GoodFile])
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range tracks[0].Samples {
		want := fixture.SampleDigest("vide", 1, i, int(s.Size))
		if s.PayloadSHA256 != want {
			t.Fatalf("video sample %d hash %s want %s", i, s.PayloadSHA256, want)
		}
	}
}

func TestDemuxTruncatedBox(t *testing.T) {
	paths := generateFixtures(t)
	_, _, err := model.Demux(paths[fixture.TruncatedFile])
	f := model.AsFault(err)
	if f == nil {
		t.Fatal("expected fault for truncated file")
	}
	if f.Code != model.CodeTruncatedBox {
		t.Fatalf("want %s, got %s", model.CodeTruncatedBox, f.Code)
	}
	if f.Stage != model.StageDemux || f.Offset <= 0 {
		t.Fatalf("fault must carry stage and input offset: %+v", f)
	}
}

func TestDemuxOutOfBoundsSampleTable(t *testing.T) {
	paths := generateFixtures(t)
	_, _, err := model.Demux(paths[fixture.BadTableFile])
	f := model.AsFault(err)
	if f == nil {
		t.Fatal("expected fault for out-of-bounds co64")
	}
	if f.Code != model.CodeSampleTable {
		t.Fatalf("want %s, got %s (offset=%d)", model.CodeSampleTable, f.Code, f.Offset)
	}
	if f.Stage != model.StageDemux || f.TrackID != 1 {
		t.Fatalf("fault must identify stage and track: %+v", f)
	}
}

func TestDemuxMissingFile(t *testing.T) {
	_, _, err := model.Demux(filepath.Join(t.TempDir(), "nope.mov"))
	if model.AsFault(err) == nil || model.AsFault(err).Code != model.CodeIO {
		t.Fatalf("expected E_IO for missing file, got %v", err)
	}
}

func TestDemuxRejectsNonMP4(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "random.bin")
	if err := writeFile(p, []byte("this is definitely not an mp4 file at all")); err != nil {
		t.Fatal(err)
	}
	_, _, err := model.Demux(p)
	if model.AsFault(err) == nil {
		t.Fatalf("expected fault for non-mp4 input, got %v", err)
	}
}
