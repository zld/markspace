package plan

import (
	"errors"
	"strings"
	"testing"

	"medialab/internal/clock"
	"medialab/internal/manifest"
	"medialab/internal/mp4"
)

func baseManifest() *manifest.Manifest {
	return &manifest.Manifest{
		Version: manifest.V1,
		ID:      "plan-fixture",
		Files: []manifest.MediaFile{{
			Path: "a.mp4", MovieTimescale: 1000,
			Tracks: []manifest.Track{
				{ID: 1, Kind: "audio", Codec: "mp4a", Timescale: 48000, ChannelCount: 2, SampleRate: 48000},
				{ID: 2, Kind: "video", Codec: "avc1", Timescale: 90000, Width: 1920, Height: 1080, FrameRate: "30000/1001"},
			},
		}},
	}
}

func TestPlanSatisfiesConstraints(t *testing.T) {
	m := baseManifest()
	cfg, err := Plan(m, nil, Metrics{QualityFloor: 0.95, MaxBitrate: 12_000_000, BudgetMs: 300_000})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(cfg.Tracks) != 2 {
		t.Fatalf("tracks = %d", len(cfg.Tracks))
	}
	var video *TrackPlan
	for i := range cfg.Tracks {
		if cfg.Tracks[i].Kind == "video" {
			video = &cfg.Tracks[i]
		}
	}
	if video == nil {
		t.Fatal("no video plan")
	}
	if video.EstimatedQuality < 0.95 {
		t.Errorf("quality %.3f below floor", video.EstimatedQuality)
	}
	if video.TargetBitrate <= 0 || cfg.TotalBitrate <= 0 {
		t.Errorf("bitrates: track=%d total=%d", video.TargetBitrate, cfg.TotalBitrate)
	}
	if cfg.TotalBitrate > 12_000_000 {
		t.Errorf("total bitrate %d exceeds ceiling", cfg.TotalBitrate)
	}
	if cfg.EstimateMs > 300_000 {
		t.Errorf("estimate %d ms exceeds budget", cfg.EstimateMs)
	}
	// Every track decision must name its source.
	for _, tp := range cfg.Tracks {
		for _, c := range tp.Constraints {
			if c.Source == "" {
				t.Errorf("track %d constraint %s has no source", tp.TrackID, c.Name)
			}
		}
	}
	if len(cfg.Constraints) < 3 {
		t.Errorf("global constraints = %+v", cfg.Constraints)
	}
}

func TestPlanUsesManifestBitrateWhenCLIIsolate(t *testing.T) {
	m := baseManifest()
	m.MaxBitrate = 5_000_000
	cfg, err := Plan(m, nil, Metrics{QualityFloor: 0.8})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if cfg.TotalBitrate > 5_000_000 {
		t.Errorf("total bitrate %d exceeds manifest ceiling", cfg.TotalBitrate)
	}
	found := false
	for _, c := range cfg.Constraints {
		if c.Name == "max_bitrate" && c.Source == "manifest" {
			found = true
		}
	}
	if !found {
		t.Errorf("manifest ceiling not recorded: %+v", cfg.Constraints)
	}
}

func TestPlanFailsWhenBudgetImpossible(t *testing.T) {
	m := baseManifest()
	_, err := Plan(m, nil, Metrics{QualityFloor: 0.95, MaxBitrate: 12_000_000, BudgetMs: 1})
	if err == nil {
		t.Fatal("expected unsatisfiable budget")
	}
	if !errors.Is(err, ErrUnsatisfiable) {
		t.Fatalf("error = %v", err)
	}
	if _, _, stage, _ := clock.Fields(err); stage != clock.StagePlan {
		t.Errorf("stage = %s", stage)
	}
}

func TestPlanFailsWhenBitrateImpossible(t *testing.T) {
	m := baseManifest()
	_, err := Plan(m, nil, Metrics{QualityFloor: 0.95, MaxBitrate: 100_000})
	if err == nil {
		t.Fatal("expected unsatisfiable bitrate")
	}
	if !errors.Is(err, ErrUnsatisfiable) {
		t.Fatalf("error = %v", err)
	}
	if !strings.Contains(err.Error(), "bitrate") {
		t.Errorf("error should name the constraint: %v", err)
	}
}

func TestPlanRejectsInvalidMetrics(t *testing.T) {
	for _, metrics := range []Metrics{
		{QualityFloor: -0.1},
		{QualityFloor: 1.1},
		{MaxBitrate: -1},
		{BudgetMs: -1},
	} {
		if _, err := Plan(baseManifest(), nil, metrics); !errors.Is(err, ErrInvalidMetrics) {
			t.Errorf("metrics %+v: %v", metrics, err)
		}
	}
}

func TestPlanUsesParsedLayoutAndExplainsConflict(t *testing.T) {
	m := baseManifest()
	parsed := map[string]*mp4.File{
		"a.mp4": {Tracks: []*mp4.Track{
			{ID: 1, Handler: [4]byte{'s', 'o', 'u', 'n'}, Layout: mp4.Layout{
				Kind: "audio", Timescale: 48000, ChannelCount: 6, SampleRate: 44100,
				Conflicts: []mp4.FieldConflict{{
					Field: "channel_count", Primary: "6", Conflicting: "2", Offset: 512,
				}},
			}},
			{ID: 2, Handler: [4]byte{'v', 'i', 'd', 'e'}, Layout: mp4.Layout{
				Kind: "video", Timescale: 90000, Width: 1280, Height: 720,
				Color: &mp4.ColorInfo{Present: true},
			}},
		}},
	}
	cfg, err := Plan(m, parsed, Metrics{QualityFloor: 0.9, MaxBitrate: 8_000_000})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	var audio, video *TrackPlan
	for i := range cfg.Tracks {
		switch cfg.Tracks[i].Kind {
		case "audio":
			audio = &cfg.Tracks[i]
		case "video":
			video = &cfg.Tracks[i]
		}
	}
	if audio.OutputChannels != 6 || audio.OutputSampleRate != 44100 {
		t.Errorf("audio layout not taken from media: %+v", audio)
	}
	if video.OutputWidth != 1280 || video.OutputHeight != 720 {
		t.Errorf("video layout not taken from media: %+v", video)
	}
	joined := strings.Join(audio.Explanation, "\n")
	if !strings.Contains(joined, "conflict on channel_count") {
		t.Errorf("conflict not explained:\n%s", joined)
	}
}

func TestPlanNeverDefaultsMissingMetadata(t *testing.T) {
	m := &manifest.Manifest{Files: []manifest.MediaFile{{
		Path: "a.mp4",
		Tracks: []manifest.Track{
			{ID: 1, Kind: "audio", Codec: "mp4a", Timescale: 48000},
			{ID: 2, Kind: "video", Codec: "avc1", Timescale: 90000},
		},
	}}}
	_, err := Plan(m, nil, Metrics{QualityFloor: 0.9})
	if err == nil {
		t.Fatal("expected missing-metadata failure")
	}
	if !errors.Is(err, ErrInvalidMetrics) {
		t.Fatalf("error = %v", err)
	}
	if !strings.Contains(err.Error(), "channel") && !strings.Contains(err.Error(), "width") {
		t.Errorf("error should name the missing field: %v", err)
	}
}

func TestQualityModelMonotone(t *testing.T) {
	prev := 1.1
	for q := 1.0; q >= 0; q -= 0.05 {
		crf := crfForQuality(q)
		modelled := qualityForCRF(crf)
		if modelled < q-0.03 {
			t.Errorf("q=%.2f -> crf=%d -> %.3f undershoots", q, crf, modelled)
		}
		if prev != 1.1 && modelled > prev+0.03 {
			t.Errorf("quality model not monotone at q=%.2f", q)
		}
		prev = modelled
	}
}

func TestPlanIsDeterministic(t *testing.T) {
	m := baseManifest()
	metrics := Metrics{QualityFloor: 0.92, MaxBitrate: 9_000_000, BudgetMs: 250_000}
	first, err := Plan(m, nil, metrics)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		again, err := Plan(m, nil, metrics)
		if err != nil {
			t.Fatal(err)
		}
		if again.TotalBitrate != first.TotalBitrate || again.EstimateMs != first.EstimateMs {
			t.Fatalf("run %d differs: %+v vs %+v", i, again, first)
		}
		if len(again.Tracks) != len(first.Tracks) {
			t.Fatalf("run %d track count", i)
		}
		for j := range again.Tracks {
			if again.Tracks[j].CRF != first.Tracks[j].CRF ||
				again.Tracks[j].TargetBitrate != first.Tracks[j].TargetBitrate {
				t.Fatalf("run %d track %d differs", i, j)
			}
		}
		if strings.Join(again.Unmet, "|") != strings.Join(first.Unmet, "|") {
			t.Fatalf("run %d unmet differs", i)
		}
	}
}

func TestPlanHonoursManifestBudgetAndQuality(t *testing.T) {
	m := baseManifest()
	m.BudgetMs = 1 // impossible for any real encode
	if _, err := Plan(m, nil, Metrics{QualityFloor: 0}); err == nil {
		t.Fatal("manifest budget must be enforced when the CLI sets none")
	} else if !errors.Is(err, ErrUnsatisfiable) {
		t.Fatalf("error = %v", err)
	}
	m.BudgetMs = 0
	m.QualityFloor = 0.99
	cfg, err := Plan(m, nil, Metrics{QualityFloor: 0})
	if err != nil {
		t.Fatal(err)
	}
	for _, tp := range cfg.Tracks {
		if tp.Kind == "video" && tp.EstimatedQuality < 0.99 {
			t.Errorf("manifest quality floor not honoured: %.3f", tp.EstimatedQuality)
		}
	}
	found := false
	for _, c := range cfg.Constraints {
		if c.Name == "quality_floor" && c.Source == "manifest" {
			found = true
		}
	}
	if !found {
		t.Errorf("manifest quality source not recorded: %+v", cfg.Constraints)
	}
}
