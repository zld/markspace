// Package verify computes and checks SHA-256 digests of processing outputs.
//
// Every digest is taken over an explicitly bounded byte span so callers never
// accidentally hash trailing data, and verification failures carry the
// expected/actual digests plus the byte range they were computed over.
package verify

import (
	"crypto/sha256"
	"encoding/hex"
	"io"

	"mediakernel/internal/fault"
)

// Span names a half-open byte range that was hashed.
type Span struct {
	Start int64
	End   int64
}

// Digest pairs a hex SHA-256 with the span it covers.
type Digest struct {
	SHA256 string
	Span   Span
}

// Bytes hashes the full buffer and returns a lowercase hex digest.
func Bytes(data []byte) Digest {
	sum := sha256.Sum256(data)
	return Digest{SHA256: hex.EncodeToString(sum[:]), Span: Span{0, int64(len(data))}}
}

// Reader hashes exactly length bytes from r. A short read is a truncation
// fault at the first missing byte rather than a silent partial digest.
func Reader(r io.Reader, length int64) (Digest, error) {
	h := sha256.New()
	n, err := io.CopyN(h, r, length)
	if err != nil {
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return Digest{}, fault.New(fault.CodeTruncatedContainer,
				"short read: got %d of %d bytes", n, length).AtOffset(n)
		}
		return Digest{}, err
	}
	return Digest{SHA256: hex.EncodeToString(h.Sum(nil)), Span: Span{0, length}}, nil
}

// SectionReader hashes [off, off+length) of a read-at source without
// materializing the whole surrounding file.
func SectionReader(r io.ReaderAt, off, length int64) (Digest, error) {
	if off < 0 || length < 0 {
		return Digest{}, fault.New(fault.CodeBadArgument,
			"negative offset %d or length %d", off, length)
	}
	d, err := Reader(io.NewSectionReader(r, off, length), length)
	if err != nil {
		return Digest{}, fault.AtOffset(err, off+fault.AsError(err).Offset)
	}
	d.Span = Span{Start: off, End: off + length}
	return d, nil
}

// Check compares an actual digest against an expected hex string.
func Check(got Digest, want string) error {
	if got.SHA256 != want {
		return fault.New(fault.CodeChecksumMismatch,
			"sha256 %s != expected %s over [%d,%d)",
			got.SHA256, want, got.Span.Start, got.Span.End).
			AtOffset(got.Span.Start)
	}
	return nil
}

// Combine folds several digests into one in a deterministic order, so a
// multi-track output has a single stable checksum.
func Combine(parts []Digest) Digest {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p.SHA256))
		var b [16]byte
		putInt64(b[:8], p.Span.Start)
		putInt64(b[8:], p.Span.End)
		h.Write(b[:])
	}
	start := int64(0)
	end := int64(0)
	if len(parts) > 0 {
		start = parts[0].Span.Start
		end = parts[len(parts)-1].Span.End
	}
	return Digest{SHA256: hex.EncodeToString(h.Sum(nil)), Span: Span{start, end}}
}

func putInt64(b []byte, v int64) {
	for i := 0; i < 8; i++ {
		b[i] = byte(v >> (8 * i))
	}
}
