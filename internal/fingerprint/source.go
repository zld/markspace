// Package fingerprint derives three independent SHA-256 hashes for a
// media file:
//
//   - ContentHash   over media payload bytes (mdat), so re-encapsulation
//     without content change is detectable separately from edits;
//   - ContainerHash over every non-metadata box byte (ftyp, moov layout,
//     sample tables ...), so an encapsulation change invalidates the
//     recovery index;
//   - MetadataHash  over metadata-bearing boxes (udta/meta/keys/ilst and
//     the mvhd/mdhd/tkhd timing headers), so a metadata-only edit also
//     invalidates the index while leaving the content cache usable.
//
// WholeHash covers the complete byte stream and is the identity used for
// exact replacement detection. Scanning is streaming and bounded: only
// a 1 MiB read window plus a depth-limited box stack are held.
package fingerprint

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"

	"continuity/internal/fault"
)

// WindowSize is the streaming read buffer size.
const WindowSize = 1 << 20

// MaxBoxDepth bounds structural recursion.
const MaxBoxDepth = 32

// Fingerprint holds the four derived hashes plus basic file facts.
type Fingerprint struct {
	Path          string `json:"path"`
	Size          int64  `json:"size"`
	WholeHash     string `json:"whole_hash"`
	ContentHash   string `json:"content_hash"`
	ContainerHash string `json:"container_hash"`
	MetadataHash  string `json:"metadata_hash"`
}

// Equal reports exact equality of every hash and the size.
func (f Fingerprint) Equal(o Fingerprint) bool {
	return f.Size == o.Size &&
		f.WholeHash == o.WholeHash &&
		f.ContentHash == o.ContentHash &&
		f.ContainerHash == o.ContainerHash &&
		f.MetadataHash == o.MetadataHash
}

// ContentKey identifies reusable rendered outputs. Two files with the
// same key produce byte-identical render results for fixed parameters.
func (f Fingerprint) ContentKey() string {
	return f.ContentHash + ":" + f.ContainerHash
}

// metadataBoxes are box types whose entire extent (header, payload and
// descendants) is routed to the metadata partition.
var metadataBoxes = map[string]bool{
	"udta": true,
	"meta": true,
	"keys": true,
	"ilst": true,
	"mvhd": true,
	"mdhd": true,
	"tkhd": true,
}

// containerBoxes are structural box types whose payload is itself a
// sequence of child boxes. Boxes with prefix fields before their child
// list (stsd, dref, meta ... each carry a full box header and sometimes
// an entry count before their children) are intentionally treated as
// leaves: for hashing their bytes are routed wholesale, keeping the
// partitions exact without parsing every field-level layout.
var containerBoxes = map[string]bool{
	"moov": true, "trak": true, "mdia": true, "minf": true,
	"stbl": true, "edts": true, "dinf": true,
	"udta": true, "wave": true, "mvex": true,
	"moof": true, "traf": true, "mfra": true, "skip": true,
}

type partition int

const (
	partContainer partition = iota
	partContent
	partMetadata
)

// frame is one open box. remaining counts every unconsumed byte of the
// box (header plus payload); it is decremented for every byte routed
// while the frame is on the stack, so a frame reaching zero is complete.
type frame struct {
	typ       string
	remaining int64
	part      partition
}

// OfFile opens path and computes its fingerprint.
func OfFile(path string) (*Fingerprint, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fault.WithPath(err, path)
	}
	if info.IsDir() {
		return nil, fault.New(fault.CodeArg, "path is a directory: %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fault.WithPath(err, path)
	}
	defer f.Close()
	return OfReader(f, info.Size(), path)
}

// OfReader consumes one full read of r. size must be the logical file
// length; a short read yields a located truncated_sample error.
func OfReader(r io.Reader, size int64, path string) (*Fingerprint, error) {
	whole, content, container, metaHash := sha256.New(), sha256.New(), sha256.New(), sha256.New()
	fp := &Fingerprint{Path: path, Size: size}

	var stack []frame
	var total int64
	var carry []byte
	buf := make([]byte, WindowSize)

	writePart := func(p partition, b []byte) {
		switch p {
		case partContent:
			content.Write(b)
		case partMetadata:
			metaHash.Write(b)
		default:
			container.Write(b)
		}
	}

	// consume routes b to the deepest frame's partition and decrements
	// the remaining count of every frame on the stack, popping frames
	// that reach zero. Routing happens before any pop so the partition
	// is always read from a live frame.
	consume := func(b []byte) {
		n := int64(len(b))
		if n == 0 || len(stack) == 0 {
			return
		}
		writePart(stack[len(stack)-1].part, b)
		for i := range stack {
			stack[i].remaining -= n
		}
		for len(stack) > 0 && stack[len(stack)-1].remaining == 0 {
			stack = stack[:len(stack)-1]
		}
	}

	// openBox parses a header and pushes the frame; the header bytes are
	// returned so the caller can consume them under the new partition.
	openBox := func(hdr []byte) (int, error) {
		boxSize := int64(u32(hdr[0:4]))
		typ := string(hdr[4:8])
		headerLen := int64(8)
		if boxSize == 1 {
			boxSize = int64(u64(hdr[8:16]))
			headerLen = 16
		} else if boxSize == 0 {
			return 0, fault.New(fault.CodeBadContainer,
				"size-zero box extending to EOF is not supported")
		}
		if boxSize < headerLen {
			return 0, fault.New(fault.CodeBadContainer,
				"box %q size %d smaller than header", typ, boxSize)
		}
		part := partContainer
		if typ == "mdat" {
			part = partContent
		}
		if metadataBoxes[typ] {
			part = partMetadata
		}
		if len(stack) > 0 {
			if pp := stack[len(stack)-1].part; pp != partContainer {
				part = pp // inherit mdat/metadata partition
			}
		}
		stack = append(stack, frame{typ: typ, remaining: boxSize, part: part})
		return int(headerLen), nil
	}

	for {
		n, err := r.Read(buf)
		if n > 0 {
			whole.Write(buf[:n])
			total += int64(n)
			data := buf[:n]
			if carry != nil {
				data = append(carry, data...)
				carry = nil
			}
			for len(data) > 0 {
				atBoundary := len(stack) == 0 ||
					(containerBoxes[stack[len(stack)-1].typ] &&
						stack[len(stack)-1].remaining > 0)
				if atBoundary {
					large := len(data) >= 4 && u32(data[0:4]) == 1
					need := 8
					if large {
						need = 16
					}
					if len(data) < need {
						carry = append(carry, data...)
						break
					}
					if len(stack) >= MaxBoxDepth {
						return nil, fault.New(fault.CodeLimit,
							"box nesting exceeds depth %d", MaxBoxDepth)
					}
					headerLen, berr := openBox(data)
					if berr != nil {
						if fe, ok := berr.(*fault.Error); ok {
							fe.Path = path
						}
						return nil, berr
					}
					consume(data[:headerLen])
					data = data[headerLen:]
					continue
				}
				// Leaf payload: route everything up to the frame's
				// remaining bytes; the frame pops on completion.
				cur := &stack[len(stack)-1]
				take := int64(len(data))
				if take > cur.remaining {
					take = cur.remaining
				}
				consume(data[:take])
				data = data[take:]
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fault.WithPath(err, path)
		}
	}
	if total != size {
		e := fault.New(fault.CodeTruncated, "short read: got %d bytes, expected %d", total, size)
		e.Path = path
		e.Offset = total
		return nil, e
	}
	if len(stack) != 0 {
		e := fault.New(fault.CodeTruncated, "unterminated box structure at end of file")
		e.Path = path
		e.Offset = total
		return nil, e
	}

	fp.WholeHash = hex.EncodeToString(whole.Sum(nil))
	fp.ContentHash = hex.EncodeToString(content.Sum(nil))
	fp.ContainerHash = hex.EncodeToString(container.Sum(nil))
	fp.MetadataHash = hex.EncodeToString(metaHash.Sum(nil))
	return fp, nil
}

func u32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func u64(b []byte) uint64 {
	return uint64(u32(b[0:4]))<<32 | uint64(u32(b[4:8]))
}
