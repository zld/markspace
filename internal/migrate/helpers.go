package migrate

import (
	"encoding/json"
	"os"
	"path/filepath"

	"mediad/internal/model"
)

func jsonUnmarshal(data []byte, v any) error { return json.Unmarshal(data, v) }

// SeedLegacyV1 writes a raw v1 manifest file and points CURRENT at it. It is
// the supported entry point for exercising the v1->v2 migration and refuses
// to act once the store already has a current version.
func (s *Store) SeedLegacyV1(v1Name string, raw []byte) error {
	if _, err := s.Pointer(); err == nil {
		return model.NewError(model.StageMigrate, "store already has a current version", nil)
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return model.NewError(model.StageMigrate, "mkdir failed: "+err.Error(), err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, v1Name), raw, 0o644); err != nil {
		return model.NewError(model.StageMigrate, "write legacy failed: "+err.Error(), err)
	}
	return s.writePointer(v1Name)
}
