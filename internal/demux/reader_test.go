package demux

import "io"

// bytesReaderAt adapts a byte slice to io.ReaderAt for tests.
type bytesReaderAt struct{ b []byte }

func newBytesReaderAt(b []byte) *bytesReaderAt { return &bytesReaderAt{b: b} }

func (r *bytesReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errNegativeOffset
	}
	if off >= int64(len(r.b)) {
		return 0, io.EOF
	}
	n := copy(p, r.b[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

type simpleErr string

func (e simpleErr) Error() string { return string(e) }

const (
	errNegativeOffset = simpleErr("negative offset")
)
