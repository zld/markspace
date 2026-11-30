package ledger

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"mediad/internal/model"
)

// ErrHashMismatch means a loaded manifest's content hash does not match a
// fresh recomputation, i.e. the file was altered or corrupted.
var ErrHashMismatch = errors.New("ledger: manifest content hash mismatch")

// SaveFile writes the manifest atomically: bytes go to a temp file in the
// same directory, are fsynced, then renamed over the target so readers never
// observe a half-written manifest.
func SaveFile(path string, m *Manifest) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return model.NewError(model.StageLedger, "mkdir failed: "+err.Error(), err)
	}
	data, err := Marshal(m)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".manifest-*.tmp")
	if err != nil {
		return model.NewError(model.StageLedger, "temp create failed: "+err.Error(), err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return model.NewError(model.StageLedger, "temp write failed: "+err.Error(), err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		cleanup()
		return model.NewError(model.StageLedger, "temp fsync failed: "+err.Error(), err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return model.NewError(model.StageLedger, "temp close failed: "+err.Error(), err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return model.NewError(model.StageLedger, "atomic rename failed: "+err.Error(), err)
	}
	return nil
}

// LoadFile reads and parses a manifest.
func LoadFile(path string) (*Manifest, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, model.NewError(model.StageLedger, "open manifest failed: "+err.Error(), err)
	}
	defer f.Close()
	return Decode(f)
}

// Decode parses a manifest from a reader.
func Decode(r io.Reader) (*Manifest, error) {
	var m Manifest
	dec := json.NewDecoder(r)
	if err := dec.Decode(&m); err != nil {
		return nil, model.NewError(model.StageLedger, "json decode failed: "+err.Error(), err)
	}
	return &m, nil
}

// Verify recomputes the content hash of a loaded manifest and returns
// ErrHashMismatch when it disagrees with the stored value. It does not trust
// the on-disk hash.
func Verify(m *Manifest) error {
	got := ContentChecksum(m.CaseID, m.Anomalies)
	if got != m.ContentHash {
		return model.NewError(model.StageLedger,
			"stored "+m.ContentHash+" != recomputed "+got, ErrHashMismatch)
	}
	return nil
}
