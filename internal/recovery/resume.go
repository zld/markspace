// Package recovery persists the pipeline stage and per-layer checkpoints
// so an interrupted export can resume each representation layer
// independently. Stages migrate created -> parsed -> composed -> exported
// -> verified; any other transition is an error.
package recovery

import (
	"encoding/json"
	"os"
	"path/filepath"

	"mediapack/internal/model"
)

// Stage is one pipeline state.
type Stage string

// Stage order. Transitions are legal only to the immediate next stage.
const (
	StageCreated  Stage = "created"
	StageParsed   Stage = "parsed"
	StageComposed Stage = "composed"
	StageExported Stage = "exported"
	StageVerified Stage = "verified"
)

var stageOrder = []Stage{StageCreated, StageParsed, StageComposed, StageExported, StageVerified}

func (s Stage) index() int {
	for i, st := range stageOrder {
		if st == s {
			return i
		}
	}
	return -1
}

// LayerCheckpoint is the recovery position of one representation layer.
type LayerCheckpoint struct {
	LastSegment int `json:"lastSegment"` // -1: nothing completed
	LastFrame   int `json:"lastFrame"`
}

// State is the persisted pipeline state.
type State struct {
	Stage  Stage                       `json:"stage"`
	Layers map[string]LayerCheckpoint `json:"layers"`
}

// FileName is the state file inside the output directory.
const FileName = "state.json"

// Load reads the state from dir; a missing file yields a fresh
// created-stage state.
func Load(dir string) (*State, error) {
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if os.IsNotExist(err) {
		return &State{Stage: StageCreated, Layers: map[string]LayerCheckpoint{}}, nil
	}
	if err != nil {
		return nil, model.New(model.CodeIO, "recovery:state", -1, "read state: %v", err)
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, model.New(model.CodeCorrupt, "recovery:state", -1, "parse state: %v", err)
	}
	if s.Layers == nil {
		s.Layers = map[string]LayerCheckpoint{}
	}
	return &s, nil
}

// Advance moves to the next stage. Illegal jumps are rejected.
func (s *State) Advance(to Stage) error {
	from, target := s.Stage.index(), to.index()
	if from < 0 || target < 0 || target != from+1 {
		return model.New(model.CodeState, "recovery:stage", -1,
			"illegal stage transition %s -> %s", s.Stage, to)
	}
	s.Stage = to
	return nil
}

// Save writes the state atomically (temp file + rename).
func (s *State) Save(dir string) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, FileName)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return model.New(model.CodeIO, "recovery:state", -1, "write state: %v", err)
	}
	return os.Rename(tmp, path)
}

// Layer returns the checkpoint of one layer (zero value when absent).
func (s *State) Layer(name string) LayerCheckpoint {
	if cp, ok := s.Layers[name]; ok {
		return cp
	}
	return LayerCheckpoint{LastSegment: -1, LastFrame: -1}
}

// SetLayer records the checkpoint of one layer.
func (s *State) SetLayer(name string, cp LayerCheckpoint) {
	s.Layers[name] = cp
}
