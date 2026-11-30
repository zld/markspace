package mp4

import (
	"bytes"
	"io"
)

// writeSeeker adapts a bytes.Buffer to io.WriteSeeker for deterministic,
// in-memory fragment generation (tests and fixtures both use it).
type writeSeeker struct {
	buf *bytes.Buffer
	pos int64
}

func newWriteSeeker(b *bytes.Buffer) io.WriteSeeker {
	return &writeSeeker{buf: b}
}

func (w *writeSeeker) Write(p []byte) (int, error) {
	end := w.pos + int64(len(p))
	if end > int64(w.buf.Len()) {
		need := end - int64(w.buf.Len())
		w.buf.Write(make([]byte, need))
	}
	copy(w.buf.Bytes()[w.pos:end], p)
	w.pos = end
	return len(p), nil
}

func (w *writeSeeker) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		w.pos = offset
	case io.SeekCurrent:
		w.pos += offset
	case io.SeekEnd:
		w.pos = int64(w.buf.Len()) + offset
	}
	return w.pos, nil
}
