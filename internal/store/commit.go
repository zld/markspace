// Package store implements atomic publication of render outputs.
//
// Writes always land in a staging directory as temp files; an output is
// only moved into the public results directory by Commit, which fsyncs
// the data and the containing directory before a rename. A crash at any
// earlier point leaves temp files behind that Resume treats as
// incomplete and discards — never as finished results. Repeated commits
// of identical content produce identical published hashes.
package store

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"

	"continuity/internal/fault"
	"continuity/internal/safe"
)

const (
	// StagingDir holds in-flight temp outputs beneath the store root.
	StagingDir = "staging"
	// PublicDir holds committed outputs beneath the store root.
	PublicDir = "outputs"
	tempSuffix = ".tmp"
)

// Store roots one staging and one public directory.
type Store struct {
	root string
}

// Open creates the directory layout and returns a store rooted at root.
func Open(root string) error {
	for _, sub := range []string{StagingDir, PublicDir} {
		if err := os.MkdirAll(filepath.Join(root, sub), 0o755); err != nil {
			return fault.WithPath(err, root)
		}
	}
	return nil
}

// New validates and opens a store at root.
func New(root string) (*Store, error) {
	if err := Open(root); err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fault.WithPath(err, root)
	}
	return &Store{root: abs}, nil
}

// StagingPath returns a safe temp path for name inside staging.
func (s *Store) StagingPath(name string) (string, error) {
	return safe.Join(filepath.Join(s.root, StagingDir), name+tempSuffix)
}

// PublicPath returns the final committed path for name.
func (s *Store) PublicPath(name string) (string, error) {
	return safe.Join(filepath.Join(s.root, PublicDir), name)
}

// Stage writes r to a staging temp file and returns its path plus digest.
func (s *Store) Stage(name string, r io.Reader) (path, sum string, size int64, err error) {
	tmp, err := s.StagingPath(name)
	if err != nil {
		return "", "", 0, err
	}
	f, err := os.Create(tmp)
	if err != nil {
		return "", "", 0, fault.WithPath(err, tmp)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), r)
	if err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return "", "", 0, fault.WithPath(err, tmp)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return "", "", 0, fault.WithPath(err, tmp)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return "", "", 0, fault.WithPath(err, tmp)
	}
	return tmp, hex.EncodeToString(h.Sum(nil)), n, nil
}

// Commit moves a staged file into the public directory atomically and
// fsyncs the directory so the rename is durable.
func (s *Store) Commit(stagingPath, name string) (string, error) {
	// Reject names that would escape the public directory.
	dst, err := s.PublicPath(name)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(stagingPath); err != nil {
		return "", fault.WithPath(err, stagingPath)
	}
	if err := os.Rename(stagingPath, dst); err != nil {
		return "", fault.WithPath(err, dst)
	}
	if err := syncDir(filepath.Dir(dst)); err != nil {
		return "", err
	}
	return dst, nil
}

// Resume inspects staging: any leftover temp file is an interrupted
// write and is removed. It returns the count discarded.
func (s *Store) Resume() (int, error) {
	dir := filepath.Join(s.root, StagingDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, fault.WithPath(err, dir)
	}
	discarded := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if err := os.Remove(p); err != nil {
			return discarded, fault.WithPath(err, p)
		}
		discarded++
	}
	return discarded, nil
}

// Published returns true when a committed file with the given name
// exists and its digest matches wantSHA (empty wantSHA skips the check).
func (s *Store) Published(name, wantSHA string) (bool, error) {
	p, err := s.PublicPath(name)
	if err != nil {
		return false, err
	}
	info, err := os.Stat(p)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fault.WithPath(err, p)
	}
	if info.IsDir() {
		return false, fault.New(fault.CodeBadContainer, "published path is a directory: %s", p)
	}
	if wantSHA == "" {
		return true, nil
	}
	sum, _, err := hashFile(p)
	if err != nil {
		return false, err
	}
	return sum == wantSHA, nil
}

// Digest hashes a committed (or any) file.
func Digest(path string) (string, int64, error) {
	return hashFile(path)
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, fault.WithPath(err, path)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, fault.WithPath(err, path)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// syncDir flushes a directory's metadata (rename) to disk.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fault.WithPath(err, dir)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		// Some filesystems reject fsync on directories; not fatal on
		// local macOS dev volumes, but surface anything else.
		return fault.WithPath(err, dir)
	}
	return nil
}
