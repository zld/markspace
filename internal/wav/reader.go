// Package wav parses uncompressed PCM RIFF/WAVE files and validates the
// sample layout. All failures are reported with a stable error code, the
// byte offset at which they were detected and the RIFF chunk path; the
// reader never silently pads a truncated tail.
package wav

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

// Stable error codes emitted by the WAV reader.
const (
	ErrNotRIFF          = "WAV_NOT_RIFF"
	ErrNotWAVE          = "WAV_NOT_WAVE"
	ErrTruncatedHeader  = "WAV_TRUNCATED_HEADER"
	ErrBadChunkLength   = "WAV_BAD_CHUNK_LENGTH"
	ErrMissingFmt       = "WAV_MISSING_FMT"
	ErrUnsupportedCodec = "WAV_UNSUPPORTED_CODEC"
	ErrBadLayout        = "WAV_BAD_LAYOUT"
	ErrMissingData      = "WAV_MISSING_DATA"
	ErrPartialFrame     = "WAV_PARTIAL_FRAME"
	ErrRangeOutOfBounds = "WAV_RANGE_OUT_OF_BOUNDS"
)

// Error carries a stable code together with the file offset and the
// RIFF chunk path (e.g. "RIFF/WAVE/fmt ") where the problem was found.
type Error struct {
	Code    string
	Offset  int64
	Path    string
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s at offset %d in %s: %s", e.Code, e.Offset, e.Path, e.Message)
}

func newErr(code string, offset int64, path, msg string) *Error {
	return &Error{Code: code, Offset: offset, Path: path, Message: msg}
}

// Format describes the PCM layout of an opened file.
type Format struct {
	SampleRate    uint32
	Channels      uint16
	BitsPerSample uint16
	// FrameSize is the byte size of one interleaved multi-channel frame.
	FrameSize int
	// DataOffset/DataLength locate the PCM payload inside the file.
	DataOffset int64
	DataLength int64
	// Frames is the number of complete sample frames.
	Frames int64
}

// Reader gives random access to a validated WAV file.
type Reader struct {
	file   *os.File
	Format Format
	// TailError is set when the data chunk ends inside a frame. The
	// reader stays usable for every complete frame before the tail.
	TailError *Error
}

const pcmFormatTag = 1

// Open validates the RIFF/WAVE structure and sample layout. A tail that
// ends mid-frame yields a Reader plus a partial-frame Error; structural
// failures return a nil reader.
func Open(path string) (*Reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	r := &Reader{}
	if err := r.parse(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	r.file = f
	if r.TailError != nil {
		return r, r.TailError
	}
	return r, nil
}

// Close releases the underlying file.
func (r *Reader) Close() error { return r.file.Close() }

func readFullAt(f *os.File, off int64, n int, path string) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, off); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, newErr(ErrTruncatedHeader, off, path, "chunk header or payload truncated")
		}
		return nil, err
	}
	return buf, nil
}

func (r *Reader) parse(f *os.File) error {
	head, err := readFullAt(f, 0, 12, "RIFF")
	if err != nil {
		return err
	}
	if !bytes.Equal(head[0:4], []byte("RIFF")) {
		return newErr(ErrNotRIFF, 0, "RIFF", "missing RIFF identifier")
	}
	if !bytes.Equal(head[8:12], []byte("WAVE")) {
		return newErr(ErrNotWAVE, 8, "RIFF/WAVE", "missing WAVE form type")
	}
	riffSize := int64(binary.LittleEndian.Uint32(head[4:8]))
	riffEnd := int64(8) + riffSize
	info, serr := f.Stat()
	if serr != nil {
		return serr
	}
	if riffEnd > info.Size() {
		// The file physically ends before the declared RIFF payload:
		// this is a truncation, not an internally inconsistent length.
		return newErr(ErrTruncatedHeader, info.Size(), "RIFF", "file truncated inside declared RIFF payload")
	}

	var (
		haveFmt, haveData bool
		off               int64 = 12
	)
	for off+8 <= riffEnd {
		hdr, err := readFullAt(f, off, 8, "RIFF/WAVE")
		if err != nil {
			return err
		}
		id := string(hdr[0:4])
		size := int64(binary.LittleEndian.Uint32(hdr[4:8]))
		payload := off + 8
		if size < 0 || payload+size > riffEnd {
			return newErr(ErrBadChunkLength, off+4, "RIFF/WAVE/"+id, "chunk length exceeds container")
		}
		switch id {
		case "fmt ":
			if err := r.parseFmt(f, payload, size); err != nil {
				return err
			}
			haveFmt = true
		case "data":
			r.Format.DataOffset = payload
			r.Format.DataLength = size
			haveData = true
		}
		// Chunks are word-aligned with a single pad byte.
		off = payload + size + (size & 1)
	}
	if !haveFmt {
		return newErr(ErrMissingFmt, 12, "RIFF/WAVE", "no fmt chunk before end of file")
	}
	if !haveData {
		return newErr(ErrMissingData, 12, "RIFF/WAVE", "no data chunk found")
	}
	fr := r.Format
	fr.Frames = fr.DataLength / int64(fr.FrameSize)
	if rem := fr.DataLength % int64(fr.FrameSize); rem != 0 {
		r.TailError = newErr(ErrPartialFrame,
			fr.DataOffset+fr.Frames*int64(fr.FrameSize),
			"RIFF/WAVE/data",
			fmt.Sprintf("%d trailing bytes do not form a complete frame", rem))
	}
	r.Format = fr
	return nil
}

func (r *Reader) parseFmt(f *os.File, payload, size int64) error {
	if size < 16 {
		return newErr(ErrBadChunkLength, payload, "RIFF/WAVE/fmt ", "fmt chunk shorter than 16 bytes")
	}
	buf, err := readFullAt(f, payload, 16, "RIFF/WAVE/fmt ")
	if err != nil {
		return err
	}
	tag := binary.LittleEndian.Uint16(buf[0:2])
	if tag != pcmFormatTag {
		return newErr(ErrUnsupportedCodec, payload, "RIFF/WAVE/fmt ",
			fmt.Sprintf("format tag %d is not uncompressed PCM (1)", tag))
	}
	ch := binary.LittleEndian.Uint16(buf[2:4])
	rate := binary.LittleEndian.Uint32(buf[4:8])
	bits := binary.LittleEndian.Uint16(buf[14:16])
	blockAlign := binary.LittleEndian.Uint16(buf[12:14])
	if ch == 0 || rate == 0 || bits == 0 || bits%8 != 0 {
		return newErr(ErrBadLayout, payload, "RIFF/WAVE/fmt ", "zero rate/channel count or non-byte bit depth")
	}
	frameSize := int(ch) * int(bits) / 8
	if int(blockAlign) != frameSize {
		return newErr(ErrBadLayout, payload+12, "RIFF/WAVE/fmt ",
			fmt.Sprintf("block alignment %d does not match channels*bits/8=%d", blockAlign, frameSize))
	}
	r.Format.SampleRate = rate
	r.Format.Channels = ch
	r.Format.BitsPerSample = bits
	r.Format.FrameSize = frameSize
	return nil
}

// ReadFrames returns the raw interleaved bytes of the half-open frame
// range [start, end). No resampling or padding is performed.
func (r *Reader) ReadFrames(start, end int64) ([]byte, error) {
	if start < 0 || end < start || end > r.Format.Frames {
		return nil, newErr(ErrRangeOutOfBounds, r.Format.DataOffset, "RIFF/WAVE/data",
			fmt.Sprintf("frame range [%d,%d) outside [0,%d)", start, end, r.Format.Frames))
	}
	off := r.Format.DataOffset + start*int64(r.Format.FrameSize)
	n := (end - start) * int64(r.Format.FrameSize)
	out := make([]byte, n)
	if _, err := r.file.ReadAt(out, off); err != nil {
		return nil, err
	}
	return out, nil
}
