// Package migrate adapts older manifest schemas to the current one through
// explicit, separately validated stages. A failed stage never replaces the
// current version: the version pointer only moves on success, atomically,
// and every successful switch keeps a rollback point whose checksum can be
// proven identical after restoring.
package migrate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"mediad/internal/ledger"
	"mediad/internal/model"
)

// Pointer file names inside the store directory.
const (
	pointerName    = "CURRENT"
	pointerBackup  = "CURRENT.bak"
	manifestV2Name = "manifest.v2.json"
)

// Stage names are reported in order so a failure is attributable.
const (
	StageAdapt    = "adapt"
	StageValidate = "validate"
	StageWrite    = "write"
	StageSwitch   = "switch"
)

// ErrNoCurrent and ErrNoRollback mark store-state failures.
var (
	ErrNoCurrent  = errors.New("migrate: no current manifest pointer")
	ErrNoRollback = errors.New("migrate: no rollback point available")
)

// legacyV1 is the superseded schema. It uses different field names and a
// compact kind vocabulary; the adapter maps it onto ledger.SchemaVersion.
type legacyV1 struct {
	Version int            `json:"version"`
	Case    string         `json:"case"`
	Items   []legacyItemV1 `json:"items"`
}

type legacyItemV1 struct {
	ID     string `json:"id"`
	Track  uint32 `json:"track"`
	SSRC   uint32 `json:"ssrc"`
	Kind   string `json:"kind"`
	Start  int64  `json:"start"`
	Length int64  `json:"length"`
	SeqLo  uint16 `json:"seq_lo"`
	SeqHi  uint16 `json:"seq_hi"`
	TLow   int64  `json:"t_lo"`
	THi    int64  `json:"t_hi"`
	CRC    string `json:"crc"`
}

var kindMap = map[string]model.AnomalyType{
	"gap": model.AnomalyGap,
	"dup": model.AnomalyDuplicate,
	"crc": model.AnomalyChecksum,
}

// Store manages versioned manifest files and the CURRENT pointer in one
// directory.
type Store struct{ dir string }

// NewStore opens (and creates) a store directory.
func NewStore(dir string) *Store { return &Store{dir: dir} }

// Dir returns the store directory.
func (s *Store) Dir() string { return s.dir }

// Pointer reads the active manifest file name.
func (s *Store) Pointer() (string, error) {
	raw, err := os.ReadFile(filepath.Join(s.dir, pointerName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", model.NewError(model.StageMigrate, ErrNoCurrent.Error(), ErrNoCurrent)
		}
		return "", model.NewError(model.StageMigrate, "read pointer failed: "+err.Error(), err)
	}
	return chomp(string(raw)), nil
}

// Current loads and verifies the manifest the pointer names.
func (s *Store) Current() (*ledger.Manifest, error) {
	name, err := s.Pointer()
	if err != nil {
		return nil, err
	}
	m, err := ledger.LoadFile(filepath.Join(s.dir, name))
	if err != nil {
		return nil, err
	}
	if err := ledger.Verify(m); err != nil {
		return nil, err
	}
	return m, nil
}

// PutInitial writes a manifest and points CURRENT at it. Used to seed a store
// and by tests; it refuses to overwrite an existing pointer.
func (s *Store) PutInitial(name string, m *ledger.Manifest) error {
	if _, err := s.Pointer(); err == nil {
		return model.NewError(model.StageMigrate, "store already has a current version", nil)
	}
	if err := ledger.SaveFile(filepath.Join(s.dir, name), m); err != nil {
		return err
	}
	return s.writePointer(name)
}

// Result reports what a migration did and the checksums involved.
type Result struct {
	Stages       []string
	NoOp         bool
	PrevName     string
	PrevHash     string
	NewHash      string
	RollbackPath string
}

// MigrateV1ToV2 runs the four stages. Any failure returns a structured error
// naming the stage and leaves CURRENT pointing at the previous version.
func (s *Store) MigrateV1ToV2(v1Data []byte) (*Result, error) {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return nil, model.NewError(model.StageMigrate, "mkdir failed: "+err.Error(), err)
	}
	// Idempotency: an already-current v2 needs no migration.
	if name, err := s.Pointer(); err == nil && name == manifestV2Name {
		return &Result{NoOp: true, Stages: []string{}}, nil
	}

	adapted, err := AdaptV1(v1Data)
	if err != nil {
		return nil, stageErr(StageAdapt, err)
	}
	if err := Validate(adapted); err != nil {
		return nil, stageErr(StageValidate, err)
	}
	res := &Result{Stages: []string{StageAdapt, StageValidate}}

	// Write stage: candidate lands beside the current version, pointer not
	// moved yet, so a failure here cannot affect readers.
	target := filepath.Join(s.dir, manifestV2Name)
	if err := ledger.SaveFile(target, adapted); err != nil {
		return nil, stageErr(StageWrite, err)
	}
	res.Stages = append(res.Stages, StageWrite)
	res.NewHash = adapted.ContentHash

	if err := s.makeRollback(); err != nil {
		return nil, stageErr(StageSwitch, err)
	}
	if err := s.writePointer(manifestV2Name); err != nil {
		return nil, stageErr(StageSwitch, err)
	}
	res.Stages = append(res.Stages, StageSwitch)
	if prev, err := s.backupManifestName(); err == nil {
		res.PrevName = prev
		res.RollbackPath = filepath.Join(s.dir, pointerBackup)
		// The backup holds the pre-migration bytes; its equivalent
		// current-schema content hash is computed through the same adapter.
		if raw, readErr := os.ReadFile(filepath.Join(s.dir, prev+".bak")); readErr == nil {
			if am, adaptErr := AdaptV1(raw); adaptErr == nil {
				res.PrevHash = am.ContentHash
			}
		}
	}
	return res, nil
}

// AdaptV1 parses the old schema and rebuilds a current-schema manifest,
// recomputing its content hash rather than trusting any legacy digest.
func AdaptV1(data []byte) (*ledger.Manifest, error) {
	var old legacyV1
	if err := jsonUnmarshal(data, &old); err != nil {
		return nil, model.NewError(model.StageMigrate, "v1 decode failed: "+err.Error(), err)
	}
	if old.Version != 1 {
		return nil, model.NewError(model.StageMigrate,
			fmt.Sprintf("unsupported source schema version %d", old.Version), nil)
	}
	if len(old.Items) > model.MaxManifestRows {
		return nil, model.NewError(model.StageMigrate, "v1 manifest exceeds row cap", nil)
	}
	l := ledger.New(old.Case, 0)
	for _, it := range old.Items {
		kind, ok := kindMap[it.Kind]
		if !ok {
			return nil, model.NewError(model.StageMigrate, "unknown v1 kind "+it.Kind, nil)
		}
		a := model.Anomaly{
			ID: it.ID, TrackID: it.Track, SourceSSRC: it.SSRC,
			Type: kind, Stage: stageForKind(kind),
			OffsetStart: it.Start, OffsetEnd: it.Start + it.Length,
			SeqStart: it.SeqLo, SeqEnd: it.SeqHi,
			TimeStart: it.TLow, TimeEnd: it.THi, Checksum: it.CRC,
		}
		if err := l.Add(a); err != nil {
			return nil, err
		}
	}
	return l.Finalize(0, 0)
}

// Validate checks an adapted manifest independently of the writer.
func Validate(m *ledger.Manifest) error {
	if m.SchemaVersion != ledger.SchemaVersion {
		return model.NewError(model.StageMigrate, "adapted manifest has wrong schema", nil)
	}
	if err := ledger.Verify(m); err != nil {
		return err
	}
	for _, a := range m.Anomalies {
		if a.OffsetStart < 0 || a.OffsetEnd < a.OffsetStart {
			return model.NewOffsetError(model.StageMigrate, a.OffsetStart,
				"adapted row has invalid interval", nil)
		}
	}
	return nil
}

// Rollback restores the pointer and manifest captured before the last switch
// and returns the checksum of the restored manifest.
func (s *Store) Rollback() (string, error) {
	raw, err := os.ReadFile(filepath.Join(s.dir, pointerBackup))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", model.NewError(model.StageMigrate, ErrNoRollback.Error(), ErrNoRollback)
		}
		return "", model.NewError(model.StageMigrate, "read pointer backup failed: "+err.Error(), err)
	}
	prevName := chomp(string(raw))
	bakManifest := filepath.Join(s.dir, prevName+".bak")
	if err := os.Rename(bakManifest, filepath.Join(s.dir, prevName)); err != nil {
		return "", model.NewError(model.StageMigrate, "restore manifest failed: "+err.Error(), err)
	}
	if err := s.writePointer(prevName); err != nil {
		return "", model.NewError(model.StageMigrate, "restore pointer failed: "+err.Error(), err)
	}
	// The restored file may predate the current schema; derive its content
	// hash through the adapter instead of forcing a current-schema decode.
	restored, err := os.ReadFile(filepath.Join(s.dir, prevName))
	if err != nil {
		return "", model.NewError(model.StageMigrate, "read restored manifest failed: "+err.Error(), err)
	}
	am, err := AdaptV1(restored)
	if err != nil {
		return "", model.NewError(model.StageMigrate, "verify restored manifest failed: "+err.Error(), err)
	}
	return am.ContentHash, nil
}

func (s *Store) makeRollback() error {
	name, err := s.Pointer()
	if err != nil {
		return err
	}
	src := filepath.Join(s.dir, name)
	data, err := os.ReadFile(src)
	if err != nil {
		return model.NewError(model.StageMigrate, "snapshot current failed: "+err.Error(), err)
	}
	if err := os.WriteFile(src+".bak", data, 0o644); err != nil {
		return model.NewError(model.StageMigrate, "write manifest backup failed: "+err.Error(), err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, pointerBackup), []byte(name+"\n"), 0o644); err != nil {
		return model.NewError(model.StageMigrate, "write pointer backup failed: "+err.Error(), err)
	}
	return nil
}

func (s *Store) backupManifestName() (string, error) {
	raw, err := os.ReadFile(filepath.Join(s.dir, pointerBackup))
	if err != nil {
		return "", err
	}
	return chomp(string(raw)), nil
}

func (s *Store) writePointer(name string) error {
	dir := s.dir
	tmp, err := os.CreateTemp(dir, ".pointer-*.tmp")
	if err != nil {
		return model.NewError(model.StageMigrate, "pointer temp failed: "+err.Error(), err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(name + "\n"); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return model.NewError(model.StageMigrate, "pointer write failed: "+err.Error(), err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return model.NewError(model.StageMigrate, "pointer close failed: "+err.Error(), err)
	}
	if err := os.Rename(tmpName, filepath.Join(dir, pointerName)); err != nil {
		_ = os.Remove(tmpName)
		return model.NewError(model.StageMigrate, "pointer rename failed: "+err.Error(), err)
	}
	return nil
}

func stageErr(stage string, err error) error {
	return model.NewError(model.StageMigrate, "stage "+stage+" failed: "+err.Error(), err)
}

func stageForKind(k model.AnomalyType) model.Stage {
	switch k {
	case model.AnomalyChecksum:
		return model.StageIngest
	case model.AnomalyDuplicate:
		return model.StageReorder
	default:
		return model.StageReorder
	}
}

func chomp(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}
