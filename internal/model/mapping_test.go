package model_test

import (
	"path/filepath"
	"testing"

	"mediakernel/internal/fixture"
	"mediakernel/internal/model"
)

func goodTracks(t *testing.T) ([]*model.Track, map[string]string) {
	t.Helper()
	paths := generateFixtures(t)
	tracks, _, err := model.Demux(paths[fixture.GoodFile])
	if err != nil {
		t.Fatalf("demux: %+v", err)
	}
	return tracks, paths
}

func TestValidateMappingOK(t *testing.T) {
	tracks, paths := goodTracks(t)
	spec, err := model.LoadMapping(paths[fixture.MapFile])
	if err != nil {
		t.Fatal(err)
	}
	mapped, err := model.ValidateMapping(spec, tracks)
	if err != nil {
		t.Fatalf("validate: %+v", err)
	}
	if len(mapped) != 2 {
		t.Fatalf("want 2 mapped tracks, got %d", len(mapped))
	}
	if mapped[0].Rule.TargetTrackID != 101 || mapped[0].Track.TrackID != 1 {
		t.Fatalf("bad mapping order: %+v", mapped[0].Rule)
	}
}

func TestValidateMappingMissingTrack(t *testing.T) {
	tracks, _ := goodTracks(t)
	spec := &model.MappingSpec{TargetTimescale: 90000, Rules: []model.MappingRule{
		{SourceTrackID: 99, TargetTrackID: 1, MediaType: "vide", Codec: "avc1"},
	}}
	_, err := model.ValidateMapping(spec, tracks)
	if model.AsFault(err) == nil || model.AsFault(err).Code != model.CodeMissingTrack {
		t.Fatalf("want E_MISSING_TRACK, got %v", err)
	}
}

func TestValidateMappingDuplicateTarget(t *testing.T) {
	tracks, _ := goodTracks(t)
	spec := &model.MappingSpec{TargetTimescale: 90000, Rules: []model.MappingRule{
		{SourceTrackID: 1, TargetTrackID: 7, MediaType: "vide", Codec: "avc1"},
		{SourceTrackID: 2, TargetTrackID: 7, MediaType: "soun", Codec: "mp4a"},
	}}
	_, err := model.ValidateMapping(spec, tracks)
	if model.AsFault(err) == nil || model.AsFault(err).Code != model.CodeDuplicateTarget {
		t.Fatalf("want E_DUPLICATE_TARGET, got %v", err)
	}
}

func TestValidateMappingCodecMismatch(t *testing.T) {
	tracks, _ := goodTracks(t)
	spec := &model.MappingSpec{TargetTimescale: 90000, Rules: []model.MappingRule{
		{SourceTrackID: 1, TargetTrackID: 7, MediaType: "vide", Codec: "mp4a"},
	}}
	_, err := model.ValidateMapping(spec, tracks)
	if model.AsFault(err) == nil || model.AsFault(err).Code != model.CodeUnsupportedCodec {
		t.Fatalf("want E_UNSUPPORTED_CODEC, got %v", err)
	}
}

func TestValidateMappingTimescaleOverflow(t *testing.T) {
	tracks, _ := goodTracks(t)
	// zero target timescale
	spec := &model.MappingSpec{Rules: []model.MappingRule{{SourceTrackID: 1, TargetTrackID: 7}}}
	if _, err := model.ValidateMapping(spec, tracks); model.AsFault(err).Code != model.CodeTimescaleOverflow {
		t.Fatalf("want overflow on zero timescale, got %v", err)
	}
	// huge DTS combined with a large target timescale overflows int64
	big := []*model.Track{{
		TrackID: 1, MediaType: model.MediaVideo, Timescale: 1,
		Codec: model.CodecConfig{Codec: model.CodecAVC1},
		Samples: []model.Sample{
			{Index: 0, DTS: 1 << 62, Duration: 1},
		},
	}}
	spec = &model.MappingSpec{TargetTimescale: 1000000, Rules: []model.MappingRule{
		{SourceTrackID: 1, TargetTrackID: 7, MediaType: "vide", Codec: "avc1"},
	}}
	if _, err := model.ValidateMapping(spec, big); model.AsFault(err) == nil ||
		model.AsFault(err).Code != model.CodeTimescaleOverflow {
		t.Fatalf("want overflow for huge DTS, got %v", err)
	}
}

func TestLoadMappingErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := model.LoadMapping(filepath.Join(dir, "nope.json")); model.AsFault(err).Code != model.CodeIO {
		t.Fatalf("want E_IO, got %v", err)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := writeFile(bad, []byte("{not json")); err != nil {
		t.Fatal(err)
	}
	if _, err := model.LoadMapping(bad); model.AsFault(err) == nil {
		t.Fatalf("want fault for invalid json, got %v", err)
	}
}
