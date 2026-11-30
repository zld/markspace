package scan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"archive-lab/internal/manifest"
	"archive-lab/internal/media"
)

// indexVersion is bumped whenever the on-disk Index layout changes. v2
// stores root-relative paths so an index is location independent: identical
// content reuses the same index slot regardless of its absolute directory.
const indexVersion = 2

// Index is the persisted input summary. It is written atomically and never
// partially committed: a failed scan leaves any previous valid index in
// place and no new index file behind. All stored paths are relative to Root;
// callers rebase them onto the current manifest directory after loading.
type Index struct {
	Version     int                `json:"version"`
	Kind        manifest.Kind      `json:"kind"`
	Root        string             `json:"root"`
	Manifest    FileInfo           `json:"manifest"`
	Files       []FileInfo         `json:"files"`
	InputDigest string             `json:"input_sha256"`
	Playlist    *manifest.Playlist `json:"playlist"`
	ScannedAt   string             `json:"scanned_at"`
	TotalBytes  int64              `json:"total_bytes"`
}

// Result is returned by Scan: the index plus whether it was rebuilt.
type Result struct {
	Index       *Index
	Rebuilt     bool
	ReuseReason string
}

// indexSlot names an index file from the manifest content digest, so equal
// manifest bytes always resolve to the same slot independent of path.
func indexSlot(manifestDigest string) string {
	return "idx-" + manifestDigest[:16] + ".json"
}

// IndexPath exposes the on-disk location for tests and cleanup tooling.
func IndexPath(stateDir, manifestDigest string) string {
	return filepath.Join(stateDir, indexSlot(manifestDigest))
}

// Scan parses the manifest, hashes the manifest plus every referenced file,
// and either reuses an existing index or performs a full rebuild. A missing
// or corrupted index always triggers a full scan rather than failing.
func Scan(ctx context.Context, stateDir, root, manifestPath string, limits Limits) (*Result, error) {
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return nil, media.Locate("scan", media.Location{Path: manifestPath}, err, "create state dir")
	}
	cleanRoot := filepath.Clean(root)

	// The manifest digest both names the index slot and proves identity.
	manifestInfo, err := HashFile(manifestPath, limits.segmentCap())
	if err != nil {
		return nil, err
	}
	idxPath := IndexPath(stateDir, manifestInfo.SHA256)

	if existing, loadErr := loadIndex(idxPath); loadErr == nil && existing != nil {
		rebase(existing, cleanRoot, manifestPath)
		if verifyExisting(ctx, existing, limits) {
			return &Result{Index: existing, Rebuilt: false, ReuseReason: "all digests unchanged"}, nil
		}
	} else if loadErr != nil && !errors.Is(loadErr, errIndexUnusable) {
		return nil, loadErr
	}
	// Missing, corrupt or any changed digest: full scan.
	idx, err := fullScan(ctx, cleanRoot, manifestPath, manifestInfo, limits)
	if err != nil {
		return nil, err
	}
	// Persist the location-independent (relative-path) form, then rebase
	// the in-memory copy back to absolute paths for immediate use.
	relativize(idx, cleanRoot, manifestPath)
	if err := atomicWriteIndex(idxPath, idx); err != nil {
		return nil, err
	}
	rebase(idx, cleanRoot, manifestPath)
	return &Result{Index: idx, Rebuilt: true}, nil
}

var errIndexUnusable = errors.New("index missing or corrupted")

// verifyExisting re-hashes the manifest and every indexed file using the
// rebased absolute paths. It returns true only when all digests still match.
func verifyExisting(ctx context.Context, idx *Index, limits Limits) bool {
	records := append([]FileInfo{idx.Manifest}, idx.Files...)
	var total int64
	for _, want := range records {
		if err := ctx.Err(); err != nil {
			return false
		}
		got, err := HashFile(want.Path, limits.segmentCap())
		if err != nil || got.SHA256 != want.SHA256 || got.Size != want.Size {
			return false
		}
		total += got.Size
		if total > limits.totalCap() {
			return false
		}
	}
	return true
}

func loadIndex(path string) (*Index, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errIndexUnusable
	}
	var idx Index
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, errIndexUnusable
	}
	if idx.Version != indexVersion || idx.InputDigest == "" || idx.Playlist == nil ||
		len(idx.Files) == 0 || idx.Manifest.SHA256 == "" {
		return nil, errIndexUnusable
	}
	return &idx, nil
}

func fullScan(ctx context.Context, root, manifestPath string,
	manifestInfo FileInfo, limits Limits) (*Index, error) {
	var pl *manifest.Playlist
	var err error
	switch filepath.Ext(manifestPath) {
	case ".m3u8", ".m3u":
		pl, err = manifest.ParseHLS(ctx, root, manifestPath)
	case ".mpd":
		pl, err = manifest.ParseDASH(ctx, root, manifestPath)
	default:
		return nil, media.Locate("scan", media.Location{Path: manifestPath},
			media.ErrInvalidDuration, "unsupported manifest extension")
	}
	if err != nil {
		return nil, err
	}

	paths := append([]string{}, pl.ReferencedFiles...)
	sort.Strings(paths)
	paths = dedup(paths)

	files := make([]FileInfo, 0, len(paths))
	var total int64
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, err := HashFile(p, limits.segmentCap())
		if err != nil {
			return nil, err
		}
		total += info.Size
		if total > limits.totalCap() {
			return nil, media.Locate("scan", media.Location{Path: p},
				media.ErrInvalidDuration,
				fmt.Sprintf("scan total %d exceeds cap %d", total, limits.totalCap()))
		}
		files = append(files, info)
	}
	if len(files) == 0 {
		return nil, media.Locate("scan", media.Location{Path: manifestPath},
			media.ErrInvalidDuration, "manifest references no scannable files")
	}
	total += manifestInfo.Size

	return &Index{
		Version:     indexVersion,
		Kind:        pl.Kind,
		Root:        root,
		Manifest:    manifestInfo,
		Files:       files,
		InputDigest: aggregateDigest(manifestInfo, files),
		Playlist:    pl,
		ScannedAt:   utcNow(),
		TotalBytes:  total,
	}, nil
}

// relativize rewrites every absolute path in the index to a root-relative
// form so the persisted index can move with its directory tree.
func relativize(idx *Index, root, manifestPath string) {
	rel := func(abs string) string {
		if r, err := filepath.Rel(root, abs); err == nil {
			return r
		}
		return abs
	}
	idx.Manifest.Path = rel(manifestPath)
	for i := range idx.Files {
		idx.Files[i].Path = rel(idx.Files[i].Path)
	}
	rewritePlaylistPaths(idx.Playlist, rel)
}

// rebase is the inverse of relativize: root-relative stored paths become
// absolute under the current root, with the manifest placed at its actual
// current location.
func rebase(idx *Index, root, manifestPath string) {
	manifestRel := idx.Manifest.Path
	abs := func(rel string) string {
		if filepath.IsAbs(rel) {
			return rel
		}
		return filepath.Join(root, rel)
	}
	idx.Manifest.Path = manifestPath
	for i := range idx.Files {
		idx.Files[i].Path = abs(idx.Files[i].Path)
	}
	rewritePlaylistPaths(idx.Playlist, abs)
	idx.Playlist.Path = manifestPath
	_ = manifestRel
}

func rewritePlaylistPaths(pl *manifest.Playlist, fn func(string) string) {
	if pl == nil {
		return
	}
	pl.Path = fn(pl.Path)
	for i := range pl.ReferencedFiles {
		pl.ReferencedFiles[i] = fn(pl.ReferencedFiles[i])
	}
	for _, rep := range pl.Representations {
		rep.Loc.Path = fn(rep.Loc.Path)
		if rep.InitURI != "" {
			rep.InitURI = fn(rep.InitURI)
		}
		for i := range rep.Segments {
			s := &rep.Segments[i]
			s.URI = fn(s.URI)
			if s.InitURI != "" {
				s.InitURI = fn(s.InitURI)
			}
			s.Loc.Path = fn(s.Loc.Path)
		}
	}
}

func atomicWriteIndex(path string, idx *Index) error {
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return media.Locate("scan", media.Location{Path: path}, err, "encode index")
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return media.Locate("scan", media.Location{Path: path}, err, "write index")
	}
	if err := os.Rename(tmp, path); err != nil {
		return media.Locate("scan", media.Location{Path: path}, err, "commit index")
	}
	return nil
}

func dedup(in []string) []string {
	seen := map[string]bool{}
	out := in[:0]
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// ManifestDigest hashes a manifest file without scanning its segments, used
// by tooling that needs the content-addressed slot name before a Scan.
func ManifestDigest(path string, cap int64) (string, error) {
	info, err := HashFile(path, cap)
	if err != nil {
		return "", err
	}
	return info.SHA256, nil
}
