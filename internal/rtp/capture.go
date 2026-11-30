package rtp

import (
	"bufio"
	"encoding/binary"
	"io"
	"os"

	"github.com/pion/rtp"

	"mediarc/internal/media"
)

// CaptureMagic prefixes every synthetic .rtpc capture file.
const CaptureMagic = "MDRTPCAP"

// CaptureReader streams length-prefixed RTP packets from a capture file. Frame
// layout: 8-byte magic, then repeated [uint32 length][RTP packet bytes]. Using a
// framing header keeps packet byte offsets exact for error localization.
type CaptureReader struct {
	file   *os.File
	reader *bufio.Reader
	offset int64
}

// OpenCapture validates the magic and returns a positioned reader.
func OpenCapture(path string) (*CaptureReader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, media.NewError(media.StageParse, media.CodeCorruptHeader,
			"cannot open capture: "+err.Error())
	}
	hdr := make([]byte, len(CaptureMagic))
	if _, err := io.ReadFull(f, hdr); err != nil {
		f.Close()
		return nil, media.NewErrorAt(media.StageParse, media.CodeTruncatedBox, 0, 0,
			"capture header truncated")
	}
	if string(hdr) != CaptureMagic {
		f.Close()
		return nil, media.NewErrorAt(media.StageParse, media.CodeCorruptHeader, 0, 0,
			"bad capture magic")
	}
	return &CaptureReader{
		file:   f,
		reader: bufio.NewReader(f),
		offset: int64(len(CaptureMagic)),
	}, nil
}

// ReadPacket returns the next RTP packet and the byte offset at which its
// frame begins. It returns io.EOF at a clean end of input.
func (c *CaptureReader) ReadPacket() (*rtp.Packet, int64, error) {
	var lenBuf [4]byte
	frameOff := c.offset
	if _, err := io.ReadFull(c.reader, lenBuf[:]); err != nil {
		if err == io.EOF {
			return nil, frameOff, io.EOF
		}
		if err == io.ErrUnexpectedEOF {
			return nil, frameOff, media.NewErrorAt(media.StageParse,
				media.CodeTruncatedBox, 0, frameOff, "truncated packet length field")
		}
		return nil, frameOff, err
	}
	n := binary.BigEndian.Uint32(lenBuf[:])
	if n == 0 || int(n) > media.MaxSampleBytes {
		return nil, frameOff, media.NewErrorAt(media.StageParse,
			media.CodeLimitExceeded, 0, frameOff, "RTP frame length out of range")
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(c.reader, buf); err != nil {
		return nil, frameOff, media.NewErrorAt(media.StageParse,
			media.CodeTruncatedBox, 0, frameOff, "truncated RTP packet body")
	}
	c.offset += 4 + int64(n)
	var pkt rtp.Packet
	if err := pkt.Unmarshal(buf); err != nil {
		return nil, frameOff, media.NewErrorAt(media.StageParse,
			media.CodeCorruptHeader, 0, frameOff, err.Error())
	}
	return &pkt, frameOff, nil
}

// Close releases the underlying file.
func (c *CaptureReader) Close() error { return c.file.Close() }
