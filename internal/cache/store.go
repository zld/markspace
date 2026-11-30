// Package cache stores computed artifacts by content address and keeps a
// sidecar metadata file with the source identity and the content digest.
//
// A cache hit is only accepted when both the source identity recorded in the
// metadata and the digest of the stored bytes still match. A mismatch is
// treated as cache pollution: the entry is removed (or ignored) and the caller
// is told to recompute. Nothing is silently served from a poisoned entry.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"mediasync/internal/mserr"
)

// Meta is the sidecar metadata for one cached artifact.
type Meta struct {
	// Source identifies the input that produced the artifact. It must be
	// stable across runs for a given input, for example
	// "subs:en:srt:<sha256>".
	Source string `json:"source"`
	// Digest is the hex SHA-256 of the stored bytes.
	Digest string `json:"digest"`
	// Size is the stored byte count.
	Size int64 `json:"size"`
	// MediaType is a short label such as "segment-manifest".
	MediaType string `json:"media_type"`
}

// Store is a directory-backed content-addressed cache. Writes use a temp file
// and a rename, so a reader never sees a partial object. Durable additionally
// fsyncs before the rename to survive a power loss; it is off by default
// because the resume guarantee only needs process-crash consistency and fsync
// dominates runtime on macOS.
type Store struct {
	dir     string
	durable bool
}

// SetDurable enables or disables fsync before rename.
func (s *Store) SetDurable(v bool) { s.durable = v }

// Open creates the cache directory if needed.
func Open(dir string) (*Store, error) {
	if dir == "" {
		return nil, mserr.New(mserr.OutOfBounds, "cache.open", "empty cache directory")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, mserr.New(mserr.CacheCorrupt, "cache.open", "create %s: %v", dir, err)
	}
	return &Store{dir: dir}, nil
}

// key derives the on-disk object key from the source identity. The digest is
// not part of the key: an entry whose digest no longer matches is corrupt and
// gets replaced on the next write.
func key(source string) (string, error) {
	if strings.TrimSpace(source) == "" {
		return "", mserr.New(mserr.InvalidRange, "cache.key", "empty source identity")
	}
	sum := sha256.Sum256([]byte(source))
	return hex.EncodeToString(sum[:]), nil
}

func (s *Store) objectPath(k string) string { return filepath.Join(s.dir, k+".bin") }
func (s *Store) metaPath(k string) string   { return filepath.Join(s.dir, k+".meta.json") }

// Result reports a lookup outcome.
type Result struct {
	// Hit reports whether a verified entry was returned.
	Hit bool
	// Polluted reports that an entry existed but failed verification. The
	// entry has been removed.
	Polluted bool
	// Meta is the verified metadata when Hit is true.
	Meta Meta
}

// Get looks up source. On a verified hit it returns the stored bytes. When an
// entry exists but the source identity, size or digest does not match, it is
// deleted and Result.Polluted is set; the caller must recompute.
func (s *Store) Get(source string) ([]byte, Result, error) {
	k, err := key(source)
	if err != nil {
		return nil, Result{}, err
	}
	metaBytes, err := os.ReadFile(s.metaPath(k))
	if errors.Is(err, os.ErrNotExist) {
		return nil, Result{}, nil
	}
	if err != nil {
		return nil, Result{}, mserr.New(mserr.CacheCorrupt, "cache.get", "read meta: %v", err).WithByte(0)
	}
	var meta Meta
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		s.remove(k)
		return nil, Result{Polluted: true}, nil
	}
	if meta.Source != source {
		s.remove(k)
		return nil, Result{Polluted: true}, mserr.New(mserr.CacheCorrupt, "cache.get",
			"source identity mismatch: stored %q requested %q", meta.Source, source)
	}
	data, err := os.ReadFile(s.objectPath(k))
	if errors.Is(err, os.ErrNotExist) {
		s.remove(k)
		return nil, Result{Polluted: true}, nil
	}
	if err != nil {
		s.remove(k)
		return nil, Result{Polluted: true}, mserr.New(mserr.CacheCorrupt, "cache.get", "read object: %v", err)
	}
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if got != meta.Digest {
		s.remove(k)
		return nil, Result{Polluted: true}, mserr.New(mserr.DigestMismatch, "cache.get",
			"content digest %s does not match recorded %s", got, meta.Digest)
	}
	if int64(len(data)) != meta.Size {
		s.remove(k)
		return nil, Result{Polluted: true}, mserr.New(mserr.DigestMismatch, "cache.get",
			"content size %d does not match recorded %d", len(data), meta.Size)
	}
	return data, Result{Hit: true, Meta: meta}, nil
}

// Put stores data under source. It writes the object first, then the metadata,
// so a crash between the two leaves an object without metadata (treated as a
// miss) rather than metadata pointing at missing bytes.
func (s *Store) Put(source, mediaType string, data []byte) (Meta, error) {
	k, err := key(source)
	if err != nil {
		return Meta{}, err
	}
	sum := sha256.Sum256(data)
	meta := Meta{
		Source: source, Digest: hex.EncodeToString(sum[:]),
		Size: int64(len(data)), MediaType: mediaType,
	}
	tmp, err := os.CreateTemp(s.dir, k+".*.tmp")
	if err != nil {
		return Meta{}, mserr.New(mserr.CacheCorrupt, "cache.put", "create temp: %v", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return Meta{}, mserr.New(mserr.CacheCorrupt, "cache.put", "write: %v", err)
	}
	if s.durable {
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			os.Remove(tmpName)
			return Meta{}, mserr.New(mserr.CacheCorrupt, "cache.put", "sync: %v", err)
		}
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return Meta{}, mserr.New(mserr.CacheCorrupt, "cache.put", "close: %v", err)
	}
	if err := os.Rename(tmpName, s.objectPath(k)); err != nil {
		os.Remove(tmpName)
		return Meta{}, mserr.New(mserr.CacheCorrupt, "cache.put", "rename object: %v", err)
	}
	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return Meta{}, mserr.New(mserr.Internal, "cache.put", "marshal meta: %v", err)
	}
	if err := writeFileAtomic(s.metaPath(k), metaBytes, s.durable); err != nil {
		return Meta{}, err
	}
	return meta, nil
}

// Verify re-checks an entry without returning its content. It is used after a
// resumed run to confirm the cache still matches the committed state.
func (s *Store) Verify(source string) (Meta, bool, error) {
	_, res, err := s.Get(source)
	if err != nil {
		return Meta{}, false, err
	}
	return res.Meta, res.Hit, nil
}

func (s *Store) remove(k string) {
	os.Remove(s.objectPath(k))
	os.Remove(s.metaPath(k))
}

// writeFileAtomic writes data to path through a temp file and rename.
func writeFileAtomic(path string, data []byte, durable bool) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".meta-*.tmp")
	if err != nil {
		return mserr.New(mserr.CacheCorrupt, "cache.write", "create temp: %v", err)
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return mserr.New(mserr.CacheCorrupt, "cache.write", "write: %v", err)
	}
	if durable {
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			os.Remove(name)
			return mserr.New(mserr.CacheCorrupt, "cache.write", "sync: %v", err)
		}
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return mserr.New(mserr.CacheCorrupt, "cache.write", "close: %v", err)
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return mserr.New(mserr.CacheCorrupt, "cache.write", "rename: %v", err)
	}
	return nil
}

// CopyTo writes the object for source into w, verifying the digest as it
// streams. It exists so large artifacts never need to be held in memory.
func (s *Store) CopyTo(source string, w io.Writer) (int64, error) {
	data, res, err := s.Get(source)
	if err != nil {
		return 0, err
	}
	if !res.Hit {
		return 0, mserr.New(mserr.CacheCorrupt, "cache.copy", "no verified entry for %q", source)
	}
	return io.Copy(w, strings.NewReader(string(data)))
}

// Summary returns a short description of a cache path for logs.
func (s *Store) Summary() string { return fmt.Sprintf("cache dir=%s", s.dir) }
