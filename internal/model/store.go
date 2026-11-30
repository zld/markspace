package model

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// State names. The lifecycle of one product is:
//
//	(no state) -> published (file renamed, state not yet committed)
//	          -> committed (state journal durably written)
const (
	StatePublished = "published"
	StateCommitted = "committed"
)

// StateFile is the durable per-output state journal.
const StateFile = "state.json"

// CrashPoint names the fault-injection moments supported by the pipeline.
const (
	CrashAfterPublish = "after-publish" // product renamed, before state commit
	CrashNone         = ""
)

// ExitTempFail is the conventional sysexits EX_TEMPFAIL code used when the
// process exits on an injected crash: operators can script around it.
const ExitTempFail = 75

// ProductState is one state journal entry keyed by derived key.
type ProductState struct {
	DerivedKey string `json:"derived_key"`
	Status     string `json:"status"`
	OutputFile string `json:"output_file"`
	OutputSHA  string `json:"output_sha256"`
	OutputSize int64  `json:"output_size"`
	Manifest   string `json:"manifest_sha256"`
}

// StateJournal is the whole state document.
type StateJournal struct {
	Version  int                      `json:"version"`
	Products map[string]*ProductState `json:"products"`
}

// Store persists the state journal inside one directory.
type Store struct{ dir string }

// NewStore opens (or lazily creates) a state store in dir.
func NewStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, NewFault(CodeIO, StageCommit, 0, "mkdir state dir: %v", err)
	}
	return &Store{dir: dir}, nil
}

func (s *Store) path() string { return filepath.Join(s.dir, StateFile) }

// Load reads the journal; a missing journal returns an empty one, not an
// error, so a fresh output directory works without bootstrap.
func (s *Store) Load() (*StateJournal, error) {
	j := &StateJournal{Version: 1, Products: map[string]*ProductState{}}
	b, err := os.ReadFile(s.path())
	if os.IsNotExist(err) {
		return j, nil
	}
	if err != nil {
		return nil, NewFault(CodeIO, StageCommit, 0, "read state: %v", err)
	}
	if err := json.Unmarshal(b, j); err != nil {
		return nil, NewFault(CodeStateCorrupt, StageCommit, 0, "parse state: %v", err)
	}
	if j.Products == nil {
		j.Products = map[string]*ProductState{}
	}
	return j, nil
}

// Commit atomically upserts one product state. The journal is serialized to a
// temp file, fsynced and renamed, guaranteeing readers never see a partial
// write.
func (s *Store) Commit(ps *ProductState) error {
	j, err := s.Load()
	if err != nil {
		return err
	}
	j.Products[ps.DerivedKey] = ps
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return NewFault(CodeStateCorrupt, StageCommit, 0, "marshal state: %v", err)
	}
	tmp, err := os.CreateTemp(s.dir, ".state-*")
	if err != nil {
		return NewFault(CodeIO, StageCommit, 0, "create state temp: %v", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return NewFault(CodeIO, StageCommit, 0, "write state: %v", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return NewFault(CodeIO, StageCommit, 0, "fsync state: %v", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return NewFault(CodeIO, StageCommit, 0, "close state: %v", err)
	}
	if err := os.Rename(tmpName, s.path()); err != nil {
		os.Remove(tmpName)
		return NewFault(CodeIO, StageCommit, 0, "rename state: %v", err)
	}
	return nil
}

// Get returns the state for a derived key, or nil when absent.
func (s *Store) Get(key string) (*ProductState, error) {
	j, err := s.Load()
	if err != nil {
		return nil, err
	}
	return j.Products[key], nil
}
