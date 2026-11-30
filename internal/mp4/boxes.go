// Package mp4 validates MP4 box boundaries and parses track sample tables,
// reporting the first locatable raw byte offset on any violation.
package mp4

import (
	"errors"
	"io"
	"os"

	gomp4 "github.com/abema/go-mp4"

	"rtpregress/internal/fault"
)

// StageParse is the pipeline stage that owns MP4/manifest validation.
const StageParse = "parse"

// Box records one box's raw extent in the source file.
type Box struct {
	Type       string
	Offset     int64
	Size       int64
	HeaderSize int64
}

// isContainer reports whether t's children should be expanded.
func isContainer(t gomp4.BoxType) bool {
	switch t {
	case gomp4.BoxTypeMoov(), gomp4.BoxTypeTrak(), gomp4.BoxTypeMdia(),
		gomp4.BoxTypeMinf(), gomp4.BoxTypeStbl(), gomp4.BoxTypeDinf():
		return true
	}
	return false
}

// Walk opens path and applies fn to every box (depth-first) after checking
// that the box extent lies inside the file. A box whose declared size runs
// past EOF is reported at the end of the file, never skipped.
func Walk(path string, fn func(b Box, h *gomp4.ReadHandle) error) error {
	f, err := os.Open(path)
	if err != nil {
		return fault.New(fault.CodeInternal, StageParse, path, -1, "open: %v", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return fault.New(fault.CodeInternal, StageParse, path, -1, "stat: %v", err)
	}
	size := st.Size()
	var maxEnd int64
	_, err = gomp4.ReadBoxStructure(f, func(h *gomp4.ReadHandle) (interface{}, error) {
		bi := h.BoxInfo
		if bi.Size < bi.HeaderSize {
			return nil, fault.New(fault.CodeBoxBound, StageParse, path, int64(bi.Offset),
				"box %s size %d smaller than header %d", bi.Type, bi.Size, bi.HeaderSize)
		}
		if bi.Offset+bi.Size > uint64(size) {
			// Truncated or overrun box: locate at end of file.
			return nil, fault.New(fault.CodeBoxBound, StageParse, path, size,
				"box %s at %d declares size %d beyond file size %d",
				bi.Type, bi.Offset, bi.Size, size)
		}
		if end := int64(bi.Offset + bi.Size); end > maxEnd {
			maxEnd = end
		}
		b := Box{Type: bi.Type.String(), Offset: int64(bi.Offset),
			Size: int64(bi.Size), HeaderSize: int64(bi.HeaderSize)}
		if err := fn(b, h); err != nil {
			return nil, err
		}
		if isContainer(bi.Type) {
			if _, err := h.Expand(); err != nil {
				return nil, err
			}
		}
		return nil, nil
	})
	if err == nil {
		if maxEnd < size {
			// The box stream ended before the file did (or vice versa a
			// trailing partial header go-mp4 treats as clean EOF).
			return fault.New(fault.CodeTruncated, StageParse, path, size,
				"file has %d trailing bytes beyond last box end %d", size-maxEnd, maxEnd)
		}
		return nil
	}
	if fe, ok := err.(*fault.Error); ok {
		return fe
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return fault.New(fault.CodeTruncated, StageParse, path, size,
			"file truncated: %v", err)
	}
	return fault.New(fault.CodeBoxBound, StageParse, path, size, "walk: %v", err)
}

// WalkBoxes returns all boxes with their raw offsets.
func WalkBoxes(path string) ([]Box, error) {
	var boxes []Box
	err := Walk(path, func(b Box, _ *gomp4.ReadHandle) error {
		boxes = append(boxes, b)
		return nil
	})
	return boxes, err
}
