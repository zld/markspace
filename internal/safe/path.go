// Package safe validates local filesystem paths before the kernel opens
// or writes anything. Untrusted inputs (segment names from manifests,
// index entries recovered from disk) are confined to a root directory:
// absolute paths and ".." traversal are rejected rather than resolved,
// so a malicious record can never escape the workspace.
package safe

import (
	"path/filepath"
	"strings"

	"continuity/internal/fault"
)

// Join resolves name against root and guarantees the result stays inside
// root. name must be a relative, single-component-or-deeper path without
// any ".." element. Symlinks are not followed here; callers must operate
// within directories they already trust.
func Join(root, name string) (string, error) {
	if name == "" {
		return "", fault.New(fault.CodeArg, "empty path element")
	}
	if filepath.IsAbs(name) {
		return "", fault.New(fault.CodeUntrusted,
			"absolute path not allowed: %q", name)
	}
	clean := filepath.Clean(name)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fault.New(fault.CodeUntrusted,
			"parent traversal not allowed: %q", name)
	}
	for _, part := range strings.Split(clean, string(filepath.Separator)) {
		if part == ".." {
			return "", fault.New(fault.CodeUntrusted,
				"parent traversal not allowed: %q", name)
		}
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fault.WithPath(err, root)
	}
	return filepath.Join(absRoot, clean), nil
}

// Within reports whether target is equal to root or located beneath it.
// Both arguments are cleaned to absolute paths first.
func Within(root, target string) (bool, error) {
	absRoot, err := filepath.Abs(filepath.Clean(root))
	if err != nil {
		return false, fault.WithPath(err, root)
	}
	absTarget, err := filepath.Abs(filepath.Clean(target))
	if err != nil {
		return false, fault.WithPath(err, target)
	}
	if absTarget == absRoot {
		return true, nil
	}
	prefix := absRoot + string(filepath.Separator)
	return strings.HasPrefix(absTarget, prefix), nil
}

// RequireWithin returns a located untrusted_path error if target escapes
// root.
func RequireWithin(root, target string) error {
	ok, err := Within(root, target)
	if err != nil {
		return err
	}
	if !ok {
		return fault.New(fault.CodeUntrusted,
			"path %q escapes root %q", target, root)
	}
	return nil
}
