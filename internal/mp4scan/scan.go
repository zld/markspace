// Package mp4scan reads MP4/MOV containers with precise error localization.
//
// Box headers are walked by this package so every failure can be attributed
// to an exact byte offset; payloads of known boxes are decoded with
// github.com/abema/go-mp4. A truncated header, a box extending past EOF or a
// corrupt sample table never causes an out-of-bounds read: every offset is
// validated against the real file size before use.
package mp4scan

import (
	"encoding/binary"
	"errors"
	"io"

	"github.com/abema/go-mp4"

	"mediakernel/internal/fault"
)

// Interval is a half-open byte range in the source file.
type Interval struct {
	Start uint64
	End   uint64
}

// Track describes one trak box and (once samples are expanded) its samples.
type Track struct {
	ID            uint32
	Handler       string // "vide", "soun", ...
	Timescale     uint32
	DurationTicks uint64
	Samples       []Sample
	Keyframes     map[uint32]bool // 1-based sample numbers
}

// Sample is one entry of the expanded sample table.
type Sample struct {
	Number     uint32 // 1-based within the track
	TrackID    uint32
	DTSStart   uint64 // decode timestamp, track timescale ticks
	DTSEnd     uint64
	FileOffset uint64 // absolute source-file byte offset
	Size       uint32
	Keyframe   bool
}

// Container is the scanned result.
type Container struct {
	MovieTimescale uint32
	Tracks         []*Track
	Mdat           []Interval // mdat payload ranges
}

type boxHeader struct {
	offset     uint64
	size       uint64
	headerSize uint64
	boxType    mp4.BoxType
}

// Scan parses the full container structure from r. The seeker's size is
// established once and used as the bound for every offset calculation.
func Scan(r io.ReadSeeker) (*Container, error) {
	fileSize, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	if fileSize == 0 {
		return nil, fault.New(fault.CodeEmptyInput, "empty container").AtOffset(0)
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	c := &Container{}
	ctx := &scanCtx{r: r, fileSize: uint64(fileSize), c: c}
	if err := ctx.walkChildren(0, uint64(fileSize), ctx.topLevel); err != nil {
		return nil, err
	}
	if len(c.Tracks) == 0 {
		return nil, fault.New(fault.CodeCorruptBox, "no trak boxes found").AtOffset(0)
	}
	return c, nil
}

type scanCtx struct {
	r        io.ReadSeeker
	fileSize uint64
	c        *Container
}

// boxCallback receives one fully validated box header positioned at payload.
type boxCallback func(h *boxHeader) error

func (s *scanCtx) walkChildren(start, end uint64, cb boxCallback) error {
	pos := start
	for pos < end {
		h, err := s.readHeader(pos, end)
		if err != nil {
			return err
		}
		// Payload bounds already validated against the file size.
		if _, err := s.r.Seek(int64(h.offset+h.headerSize), io.SeekStart); err != nil {
			return err
		}
		if err := cb(h); err != nil {
			return err
		}
		pos = h.offset + h.size
		if _, err := s.r.Seek(int64(pos), io.SeekStart); err != nil {
			return err
		}
	}
	if pos != end {
		return fault.New(fault.CodeCorruptBox, "child walk overran parent").AtOffset(int64(end))
	}
	return nil
}

func (s *scanCtx) readHeader(pos, parentEnd uint64) (*boxHeader, error) {
	hdr := make([]byte, 16)
	n, err := io.ReadFull(s.r, hdr[:8])
	if err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return nil, fault.New(fault.CodeTruncatedContainer,
				"box header truncated after %d/8 bytes", n).AtOffset(int64(pos))
		}
		return nil, err
	}
	size32 := binary.BigEndian.Uint32(hdr[0:4])
	var boxType mp4.BoxType
	copy(boxType[:], hdr[4:8])
	h := &boxHeader{offset: pos, headerSize: 8, boxType: boxType}
	switch size32 {
	case 0: // box extends to end of file
		h.size = s.fileSize - pos
	case 1: // 64-bit largesize
		if _, err := io.ReadFull(s.r, hdr[8:16]); err != nil {
			return nil, fault.New(fault.CodeTruncatedContainer,
				"largesize truncated").AtOffset(int64(pos + 8))
		}
		h.headerSize = 16
		h.size = binary.BigEndian.Uint64(hdr[8:16])
	default:
		h.size = uint64(size32)
	}
	if h.size < h.headerSize {
		return nil, fault.New(fault.CodeCorruptBox,
			"box %s size %d smaller than header", h.boxType.String(), h.size).
			AtOffset(int64(pos))
	}
	if h.offset+h.size > s.fileSize {
		// First byte the header promises but the file cannot provide.
		return nil, fault.New(fault.CodeTruncatedContainer,
			"box %s [%d,+%d) extends past file size %d",
			h.boxType.String(), h.offset, h.size, s.fileSize).
			AtOffset(int64(s.fileSize))
	}
	if h.offset+h.size > parentEnd {
		return nil, fault.New(fault.CodeCorruptBox,
			"box %s overflows parent", h.boxType.String()).AtOffset(int64(pos))
	}
	return h, nil
}

// unmarshal decodes the payload of h into dst using go-mp4.
func (s *scanCtx) unmarshal(h *boxHeader, dst mp4.IBox) error {
	if _, err := s.r.Seek(int64(h.offset+h.headerSize), io.SeekStart); err != nil {
		return err
	}
	if _, err := mp4.Unmarshal(s.r, h.size-h.headerSize, dst, mp4.Context{}); err != nil {
		return fault.New(fault.CodeCorruptBox, "decode %s: %v",
			h.boxType.String(), err).AtOffset(int64(h.offset + h.headerSize))
	}
	return nil
}

func (s *scanCtx) topLevel(h *boxHeader) error {
	switch h.boxType {
	case mp4.BoxTypeMvhd():
		var mvhd mp4.Mvhd
		if err := s.unmarshal(h, &mvhd); err != nil {
			return err
		}
		s.c.MovieTimescale = mvhd.Timescale
	case mp4.BoxTypeMoov():
		return s.walkMoov(h)
	case mp4.BoxTypeMdat():
		s.c.Mdat = append(s.c.Mdat, Interval{
			Start: h.offset + h.headerSize,
			End:   h.offset + h.size,
		})
	}
	return nil
}

func (s *scanCtx) walkMoov(moov *boxHeader) error {
	start := moov.offset + moov.headerSize
	end := moov.offset + moov.size
	return s.walkChildren(start, end, func(h *boxHeader) error {
		switch h.boxType {
		case mp4.BoxTypeMvhd():
			var mvhd mp4.Mvhd
			if err := s.unmarshal(h, &mvhd); err != nil {
				return err
			}
			s.c.MovieTimescale = mvhd.Timescale
		case mp4.BoxTypeTrak():
			return s.walkTrak(h)
		}
		return nil
	})
}
