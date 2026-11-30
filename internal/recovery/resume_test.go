package recovery

import (
	"testing"

	"mediapack/internal/model"
)

func TestStageTransitions(t *testing.T) {
	s := &State{Stage: StageCreated, Layers: map[string]LayerCheckpoint{}}
	if err := s.Advance(StageComposed); !model.IsCode(err, model.CodeState) {
		t.Fatalf("skip transition must fail: %v", err)
	}
	if err := s.Advance(StageParsed); err != nil {
		t.Fatalf("legal transition: %v", err)
	}
	if err := s.Advance(StageVerified); !model.IsCode(err, model.CodeState) {
		t.Fatalf("jump transition must fail: %v", err)
	}
	for _, st := range []Stage{StageComposed, StageExported, StageVerified} {
		if err := s.Advance(st); err != nil {
			t.Fatalf("legal transition to %s: %v", st, err)
		}
	}
	if s.Stage != StageVerified {
		t.Fatalf("stage = %s", s.Stage)
	}
}

func TestCheckpointRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if s.Stage != StageCreated {
		t.Fatalf("fresh state stage = %s", s.Stage)
	}
	s.SetLayer("low", LayerCheckpoint{LastSegment: 1, LastFrame: 7})
	if err := s.Save(dir); err != nil {
		t.Fatalf("Save: %v", err)
	}
	got, err := Load(dir)
	if err != nil {
		t.Fatalf("Load saved: %v", err)
	}
	cp := got.Layer("low")
	if cp.LastSegment != 1 || cp.LastFrame != 7 {
		t.Fatalf("checkpoint = %+v", cp)
	}
	if missing := got.Layer("high"); missing.LastSegment != -1 || missing.LastFrame != -1 {
		t.Fatalf("missing layer checkpoint = %+v", missing)
	}
}
