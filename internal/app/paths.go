package app

import (
	"path/filepath"
	"strings"
)

// ErrPathOutsideRoot marks a path that escapes the explicit input or
// working directory. The kernel only reads from the generated input
// directory and writes under the chosen working directory.
const ErrPathOutsideRoot = "PATH_OUTSIDE_ROOT"

// WithinRoot reports whether path is contained inside root after
// cleaning both elements. Symlinks are not followed here; callers
// operate on freshly generated, trusted local directories.
func WithinRoot(root, path string) bool {
	rootAbs, err := filepath.Abs(filepath.Clean(root))
	if err != nil {
		return false
	}
	targetAbs, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return false
	}
	if targetAbs == rootAbs {
		return true
	}
	// Require a real boundary so "/tmp/work" does not match "/tmp/work2".
	return strings.HasPrefix(targetAbs, rootAbs+string(filepath.Separator))
}

// assertRoot returns false when path escapes root.
func assertRoot(root, path string) bool {
	return WithinRoot(root, path)
}
