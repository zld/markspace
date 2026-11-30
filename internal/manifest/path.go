package manifest

import (
	"path/filepath"
	"strings"

	"archive-lab/internal/media"
)

// ResolveUnderRoot resolves uri against the manifest directory and rejects
// any result escaping root. Absolute URIs and scheme-bearing URIs are
// rejected because only local files are supported.
func ResolveUnderRoot(root, manifestPath, uri string) (string, error) {
	if uri == "" {
		return "", media.Locate("resolve", media.Location{Path: manifestPath},
			media.ErrInvalidDuration, "empty segment URI")
	}
	if strings.Contains(uri, "://") || strings.HasPrefix(uri, "//") {
		return "", media.Locate("resolve", media.Location{Path: manifestPath},
			media.ErrInvalidDuration, "remote URI not supported: "+uri)
	}
	cleanRoot := filepath.Clean(root)
	base := filepath.Dir(manifestPath)
	var candidate string
	if filepath.IsAbs(uri) {
		candidate = filepath.Clean(uri)
	} else {
		candidate = filepath.Clean(filepath.Join(base, uri))
	}
	rel, err := filepath.Rel(cleanRoot, candidate)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", media.Locate("resolve", media.Location{Path: manifestPath},
			media.ErrInvalidDuration, "path escapes input root: "+uri)
	}
	return candidate, nil
}
