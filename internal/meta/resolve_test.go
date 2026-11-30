package meta

import (
	"testing"

	"mediapipeline/internal/model"
)

func videoTrack() *model.TrackDesc {
	return &model.TrackDesc{ID: "v1", Kind: model.KindVideo, Width: 1920, Height: 1080}
}

func TestResolveClean(t *testing.T) {
	tr := videoTrack()
	tr.Crop = model.Sourced[model.Crop]{Set: true, Source: "mp4:crp0", Offset: 42,
		Value: model.Crop{X: 10, Y: 20, Width: 640, Height: 360}}
	tr.Colors = []model.Sourced[model.ColorDesc]{{
		Set: true, Source: "mp4:colr", Offset: 7,
		Value: model.ColorDesc{Tag: "nclx", Primaries: 1, Transfer: 2, Matrix: 6},
	}, {
		Set: true, Source: "mxf:klv", Offset: 99,
		Value: model.ColorDesc{Tag: "nclx", Primaries: 1, Transfer: 2, Matrix: 6},
	}}
	if r := Resolve([]*model.TrackDesc{tr}); !r.OK() {
		t.Fatalf("expected clean resolution, got %v", r.Errors)
	}
	if tr.ColorUnresolved {
		t.Fatal("equal colors must not be marked unresolved")
	}
	// Original values and provenance stay intact.
	if tr.Crop.Value.Width != 640 || tr.Crop.Source != "mp4:crp0" {
		t.Fatal("crop value/source altered")
	}
}

func TestIllegalCropOutOfBounds(t *testing.T) {
	tr := videoTrack()
	tr.Crop = model.Sourced[model.Crop]{Set: true, Source: "mp4:crp0", Offset: 123,
		Value: model.Crop{X: 1800, Y: 0, Width: 640, Height: 360}}
	r := Resolve([]*model.TrackDesc{tr})
	if r.OK() || r.Errors[0].Code != model.CodeCropIllegal {
		t.Fatalf("want crop error, got %v", r.Errors)
	}
	if r.Errors[0].Track != "v1" || r.Errors[0].Offset != 123 {
		t.Fatalf("error must carry track and offset, got %v", r.Errors[0])
	}
}

func TestIllegalCropZeroExtent(t *testing.T) {
	tr := videoTrack()
	tr.Crop = model.Sourced[model.Crop]{Set: true, Offset: 5,
		Value: model.Crop{Width: 100, Height: 0}}
	if r := Resolve([]*model.TrackDesc{tr}); r.OK() || r.Errors[0].Code != model.CodeCropIllegal {
		t.Fatalf("want zero-extent crop error, got %v", r.Errors)
	}
}

func TestColorConflict(t *testing.T) {
	tr := videoTrack()
	tr.Colors = []model.Sourced[model.ColorDesc]{{
		Source: "mp4:colr", Offset: 11,
		Value: model.ColorDesc{Tag: "nclx", Primaries: 1, Transfer: 1, Matrix: 1},
	}, {
		Source: "mxf:klv", Offset: 88,
		Value: model.ColorDesc{Tag: "nclx", Primaries: 9, Transfer: 16, Matrix: 9},
	}}
	r := Resolve([]*model.TrackDesc{tr})
	if r.OK() || r.Errors[0].Code != model.CodeColorConflict {
		t.Fatalf("want color conflict, got %v", r.Errors)
	}
	if !tr.ColorUnresolved {
		t.Fatal("track must be marked unresolved")
	}
	if len(tr.Colors) != 2 || tr.Colors[0].Value.Primaries != 1 {
		t.Fatal("original color declarations must be retained, not overwritten")
	}
}

func TestFullRangeIsConflict(t *testing.T) {
	tr := videoTrack()
	tr.Colors = []model.Sourced[model.ColorDesc]{
		{Value: model.ColorDesc{Tag: "nclx", Primaries: 1, Transfer: 2, Matrix: 6, FullRange: false}},
		{Value: model.ColorDesc{Tag: "nclx", Primaries: 1, Transfer: 2, Matrix: 6, FullRange: true}},
	}
	if r := Resolve([]*model.TrackDesc{tr}); r.OK() {
		t.Fatal("full-range flag mismatch is a conflict")
	}
}
