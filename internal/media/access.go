package media

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
)

// SampleBytes returns the bytes of one placed sample from the media image.
func (m *Media) SampleBytes(trackID uint32, index int) ([]byte, bool) {
	for _, t := range m.Tracks {
		if t.ID != trackID {
			continue
		}
		for _, s := range t.Samples {
			if s.Index != index {
				continue
			}
			end := s.Offset + s.Size
			if s.Offset < 0 || end > int64(len(m.Bytes)) {
				return nil, false
			}
			return m.Bytes[s.Offset:end], true
		}
	}
	return nil, false
}

// HashRange hashes a contiguous byte window of the media image.
func (m *Media) HashRange(offset, size int64) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(newBytesReaderAt(m.Bytes), offset, size)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// HashSamples hashes a set of samples of one track, in decode order.
func (m *Media) HashSamples(trackID uint32, indices []int) (string, error) {
	h := sha256.New()
	for _, idx := range indices {
		b, ok := m.SampleBytes(trackID, idx)
		if !ok {
			return "", errSpec("missing sample")
		}
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// SampleIndicesInWindow returns the zero-based sample indices whose decode
// time falls in [start, start+duration).
func (m *Media) SampleIndicesInWindow(trackID uint32, start, duration int64) []int {
	var out []int
	for _, t := range m.Tracks {
		if t.ID != trackID {
			continue
		}
		for _, s := range t.Samples {
			if s.DTS >= start && s.DTS < start+duration {
				out = append(out, s.Index)
			}
		}
	}
	return out
}

type bytesReaderAt struct{ b []byte }

func newBytesReaderAt(b []byte) *bytesReaderAt { return &bytesReaderAt{b: b} }

func (r *bytesReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(r.b)) {
		return 0, io.EOF
	}
	n := copy(p, r.b[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
