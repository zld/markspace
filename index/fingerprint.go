// Package index persists per-input fingerprints, parse results and offline
// checkpoints so that interrupted jobs can resume without republishing stale
// data.
//
// Three independent digests are kept:
//
//	container  — bytes that define how the file is parsed (box layout, sizes)
//	metadata   — payload of timed metadata boxes
//	replace    — full content, which detects in-place replacement at the same
//	             path even when size and mtime are unchanged
//
// A container change rebuilds the parse index; a metadata-only change expires
// the metadata cache and the affected index records without forcing a reparse.
package index

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// Digest is a SHA-256 digest rendered as lowercase hex.
type Digest string

// Hex returns the digest as a string.
func (d Digest) Hex() string { return string(d) }

// IsZero reports whether the digest is empty.
func (d Digest) IsZero() bool { return d == "" }

// MarshalJSON renders the digest as a plain string.
func (d Digest) MarshalJSON() ([]byte, error) { return json.Marshal(string(d)) }

// UnmarshalJSON parses a plain string digest.
func (d *Digest) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	if s != "" && len(s) != 64 {
		return fmt.Errorf("index: digest %q is not sha256 hex", s)
	}
	*d = Digest(s)
	return nil
}

// hashOf writes length-prefixed parts into a SHA-256 state. Length prefixes
// prevent ambiguous concatenations ("ab"+"c" vs "a"+"bc").
func hashOf(parts ...[]byte) Digest {
	h := sha256.New()
	for _, p := range parts {
		var n [8]byte
		for i := 0; i < 8; i++ {
			n[i] = byte(uint64(len(p)) >> (8 * (7 - i)))
		}
		h.Write(n[:])
		h.Write(p)
	}
	return Digest(hex.EncodeToString(h.Sum(nil)))
}

// Fingerprint names one input file and the three digests derived from it.
type Fingerprint struct {
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	Container  Digest `json:"container"`
	Metadata   Digest `json:"metadata"`
	Content    Digest `json:"content"`
	ParseIndex Digest `json:"parse_index"`
}

// SameContent reports whether two fingerprints describe the same file bytes.
func (f Fingerprint) SameContent(o Fingerprint) bool {
	return f.Size == o.Size && f.Content == o.Content && f.Container == o.Container && f.Metadata == o.Metadata
}

// ContainerChanged reports whether the parse-relevant structure differs.
func (f Fingerprint) ContainerChanged(o Fingerprint) bool {
	return f.Size != o.Size || f.Container != o.Container || f.ParseIndex != o.ParseIndex
}

// MetadataChanged reports whether only timed-metadata payloads differ.
func (f Fingerprint) MetadataChanged(o Fingerprint) bool {
	return f.Metadata != o.Metadata
}

// digestReader hashes a reader in fixed-size chunks so that multi-gigabyte
// inputs do not require buffering.
func digestReader(r io.Reader) (Digest, int64, error) {
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return "", n, err
	}
	return Digest(hex.EncodeToString(h.Sum(nil))), n, nil
}

// FileExists reports whether path is a regular file.
func FileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// Span is a half-open byte range [Off, Off+Len) inside one input file.
type Span struct {
	Off int64 `json:"off"`
	Len int64 `json:"len"`
}

// Regions separates bytes that define parsing from bytes that only carry
// timed-metadata payloads. A scanner (the media package) decides the split
// after inspecting box structure.
type Regions struct {
	// Container covers box headers, moov, and fragment headers: anything
	// whose corruption changes how the file must be parsed.
	Container []Span
	// Metadata covers emsg payloads, subtitle samples and ID3 tags.
	Metadata []Span
}

// Scanner extracts fingerprint regions and a parse-index digest from a file.
type Scanner interface {
	// Scan returns the regions plus an opaque, deterministic digest of the
	// parse index (track table, sample tables, fragment list).
	Scan(path string) (Regions, Digest, error)
}

// FingerprintFile hashes one file. Content is hashed over the whole file;
// Container and Metadata are hashed over the scanner's regions only, so a
// changed subtitle payload leaves Container untouched while a moved moof
// changes both.
func FingerprintFile(path string, sc Scanner) (Fingerprint, error) {
	f, err := os.Open(path)
	if err != nil {
		return Fingerprint{}, fmt.Errorf("index: open %s: %w", path, err)
	}
	defer f.Close()

	regions, parseIndex, err := sc.Scan(path)
	if err != nil {
		return Fingerprint{}, fmt.Errorf("index: scan %s: %w", path, err)
	}

	content, size, err := digestReader(f)
	if err != nil {
		return Fingerprint{}, fmt.Errorf("index: hash %s: %w", path, err)
	}
	container, err := hashSpans(f, regions.Container, size)
	if err != nil {
		return Fingerprint{}, fmt.Errorf("index: container %s: %w", path, err)
	}
	metadata, err := hashSpans(f, regions.Metadata, size)
	if err != nil {
		return Fingerprint{}, fmt.Errorf("index: metadata %s: %w", path, err)
	}
	return Fingerprint{
		Path:       path,
		Size:       size,
		Container:  container,
		Metadata:   metadata,
		Content:    content,
		ParseIndex: parseIndex,
	}, nil
}

// hashSpans hashes the concatenation of spans, preserving offsets so that a
// moved box changes the digest. Spans must descend the file in order.
func hashSpans(r io.ReaderAt, spans []Span, size int64) (Digest, error) {
	h := sha256.New()
	buf := make([]byte, 64<<10)
	var prevEnd int64
	for i, sp := range spans {
		if sp.Off < 0 || sp.Len < 0 || sp.Off+sp.Len > size {
			return "", fmt.Errorf("index: span %d [%d,%d) outside file of %d bytes", i, sp.Off, sp.Off+sp.Len, size)
		}
		if i > 0 && sp.Off < prevEnd {
			return "", fmt.Errorf("index: span %d at %d overlaps previous end %d", i, sp.Off, prevEnd)
		}
		prevEnd = sp.Off + sp.Len
		var hdr [16]byte
		for j := 0; j < 8; j++ {
			hdr[j] = byte(uint64(sp.Off) >> (8 * (7 - j)))
			hdr[8+j] = byte(uint64(sp.Len) >> (8 * (7 - j)))
		}
		h.Write(hdr[:])
		remaining := sp.Len
		pos := sp.Off
		for remaining > 0 {
			n := int64(len(buf))
			if remaining < n {
				n = remaining
			}
			read, err := r.ReadAt(buf[:n], pos)
			if err != nil && err != io.EOF {
				return "", err
			}
			if int64(read) != n {
				return "", io.ErrUnexpectedEOF
			}
			h.Write(buf[:n])
			pos += n
			remaining -= n
		}
	}
	return Digest(hex.EncodeToString(h.Sum(nil))), nil
}
