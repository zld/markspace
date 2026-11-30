package pipeline

import (
	"media-check/internal/rollback"
)

// rollbackInspect reports complete-and-verified for a release directory.
func rollbackInspect(dir string) (bool, error) {
	rel, err := rollback.Inspect(dir)
	if err != nil {
		return false, err
	}
	return rel.Complete && rel.Verified, nil
}

// OffscreenFrameHashesDebug exposes frame hashes for determinism checks when
// measurement was skipped (returns nil).
func (c CodecResult) OffscreenFrameHashesDebug() []string {
	if c.Offscreen == nil {
		return nil
	}
	return c.Offscreen.Framehashes
}

func rollbackActive(root string) (string, error) { return rollback.Active(root) }
