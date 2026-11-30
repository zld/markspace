// Package scan walks ISO/IEC 14496-12 box structures with bounded resources
// and records the absolute offset of every box and the first unparseable
// byte. The parser is hand-rolled so fault offsets are under our control;
// github.com/abema/go-mp4 is used as an independent structural cross-check
// and to decode ftyp brands on accepted inputs.
package scan

import (
	"bytes"
	"io"

	"github.com/abema/go-mp4"

	"relayctl/internal/fault"
)

const (
	smallHeader = 8
	largeHeader = 16
)

// Limits bounds resource usage so a malicious declaration cannot exhaust the
// node. Zero fields fall back to DefaultLimits.
type Limits struct {
	MaxFileBytes  int64
	MaxBoxBytes   int64
	MaxDepth      int
	MaxBoxCount   int
	MaxContainer  int64
}

// DefaultLimits is applied when callers pass a zero Limits.
var DefaultLimits = Limits{
	MaxFileBytes: 256 << 20, // 256 MiB
	MaxBoxBytes:  0,        // zero: bounded only by MaxFileBytes
	MaxDepth:     16,
	MaxBoxCount:  1 << 16,
	MaxContainer: 1 << 20, // 1 MiB declared container payload
}

// BoxNode is one entry in the scanned box tree.
type BoxNode struct {
	Type       string
	Offset     int64
	HeaderSize int
	Size       int64
	Depth      int
	Children   []*BoxNode
}

// Tree is the full scan result.
type Tree struct {
	Roots  []*BoxNode
	Brands []string
}

// Flatten returns the nodes in depth-first pre-order.
func (t *Tree) Flatten() []*BoxNode {
	var out []*BoxNode
	var walk func(n *BoxNode)
	walk = func(n *BoxNode) {
		out = append(out, n)
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, r := range t.Roots {
		walk(r)
	}
	return out
}

// containers are the only boxes whose payload is descended into by the
// self-generated fixtures and the declared supported profiles.
var containers = map[string]bool{
	"moov": true, "trak": true, "mdia": true, "minf": true,
	"dinf": true, "stbl": true, "edts": true, "udta": true,
}

// Scan parses data as a sequence of top-level boxes. On malformed input the
// returned *fault.Error carries the offset of the first unparseable byte.
func Scan(data []byte, lim Limits) (*Tree, error) {
	if lim == (Limits{}) {
		lim = DefaultLimits
	}
	if int64(len(data)) > lim.MaxFileBytes {
		return nil, fault.New(fault.CodeSizeExceeded,
			"file %d bytes exceeds limit %d", len(data), lim.MaxFileBytes).
			At(fault.Location{Component: "scan"})
	}
	r := bytes.NewReader(data)
	tree := &Tree{}
	count := 0
	if err := walk(r, 0, int64(len(data)), int64(len(data)), 0, lim, &count, &tree.Roots); err != nil {
		return nil, err
	}
	// Independent structural validation through go-mp4; also harvests brands.
	brands, err := crossValidate(data)
	if err != nil {
		return nil, fault.As(err).At(fault.Location{Component: "scan"})
	}
	tree.Brands = brands
	return tree, nil
}

func walk(r io.ReadSeeker, start, end, fileEnd int64, depth int, lim Limits, count *int, out *[]*BoxNode) error {
	pos := start
	for pos < end {
		// A partial header means the stream ended mid-box: the first missing
		// byte is the cut itself, not the box start.
		if avail := end - pos; avail < smallHeader {
			return truncated("box header", end)
		}
		*count++
		if *count > lim.MaxBoxCount {
			return fault.New(fault.CodeSizeExceeded, "box count exceeds %d", lim.MaxBoxCount).
				At(fault.Location{Component: "scan", Offset: pos})
		}
		hdr := make([]byte, largeHeader)
		if _, err := r.Seek(pos, io.SeekStart); err != nil {
			return fault.As(err).At(fault.Location{Component: "scan", Offset: pos})
		}
		if _, err := io.ReadFull(r, hdr[:smallHeader]); err != nil {
			return truncated("box header", end)
		}
		size32 := int64(hdr[0])<<24 | int64(hdr[1])<<16 | int64(hdr[2])<<8 | int64(hdr[3])
		typ := string(hdr[4:8])
		hsize := smallHeader

		switch size32 {
		case 0: // box extends to EOF
			size32 = end - pos
		case 1: // 64-bit largesize
			if avail := end - pos; avail < largeHeader {
				return truncated("largesize field", end)
			}
			if _, err := io.ReadFull(r, hdr[smallHeader:largeHeader]); err != nil {
				return truncated("largesize field", end)
			}
			size32 = int64(hdr[8])<<56 | int64(hdr[9])<<48 | int64(hdr[10])<<40 |
				int64(hdr[11])<<32 | int64(hdr[12])<<24 | int64(hdr[13])<<16 |
				int64(hdr[14])<<8 | int64(hdr[15])
			hsize = largeHeader
		}
		if size32 < int64(hsize) {
			return fault.New(fault.CodeBadLength,
				"declared size %d smaller than %d-byte header", size32, hsize).
				At(fault.Location{Component: "scan", Box: typ, Offset: pos})
		}
		declaredEnd := pos + size32
		switch {
		case declaredEnd > end:
			// The box claims bytes beyond the enclosing container/file. When
			// the declaration runs past the physical EOF the stream was cut:
			// report the first byte that is not there. Otherwise the length
			// field itself is inconsistent with its parent box.
			if end >= fileEnd {
				return fault.New(fault.CodeTruncatedBox,
					"box %q payload truncated at EOF", typ).
					At(fault.Location{Component: "scan", Box: typ, Offset: end})
			}
			return fault.New(fault.CodeBadLength,
				"box %q size %d overruns enclosing box ending at %d", typ, size32, end).
				At(fault.Location{Component: "scan", Box: typ, Offset: pos})
		case declaredEnd > fileEnd:
			return fault.New(fault.CodeTruncatedBox,
				"box %q payload truncated at EOF", typ).
				At(fault.Location{Component: "scan", Box: typ, Offset: fileEnd})
		}
		// A zero per-box limit means "bounded only by the overall file cap".
		if lim.MaxBoxBytes > 0 && size32 > lim.MaxBoxBytes {
			return fault.New(fault.CodeSizeExceeded,
				"box %q size %d exceeds per-box limit", typ, size32).
				At(fault.Location{Component: "scan", Box: typ, Offset: pos})
		}
		node := &BoxNode{Type: typ, Offset: pos, HeaderSize: hsize, Size: size32, Depth: depth}
		*out = append(*out, node)

		payloadEnd := pos + size32
		if containers[typ] {
			if depth+1 > lim.MaxDepth {
				return fault.New(fault.CodeDepthExceeded,
					"container nesting exceeds depth %d", lim.MaxDepth).
					At(fault.Location{Component: "scan", Box: typ, Offset: pos})
			}
			if size32-int64(hsize) > lim.MaxContainer {
				return fault.New(fault.CodeSizeExceeded,
					"container %q payload exceeds limit", typ).
					At(fault.Location{Component: "scan", Box: typ, Offset: pos})
			}
			if err := walk(r, pos+int64(hsize), payloadEnd, fileEnd, depth+1, lim, count, &node.Children); err != nil {
				return err
			}
		}
		pos = payloadEnd
	}
	return nil
}

func truncated(what string, offset int64) error {
	return fault.New(fault.CodeTruncatedBox, "%s cut short", what).
		At(fault.Location{Component: "scan", Offset: offset})
}

// crossValidate re-parses accepted input with go-mp4 so two independent
// parsers must agree, and extracts the ftyp brand list.
func crossValidate(data []byte) ([]string, error) {
	var brands []string
	seen := 0
	handler := func(h *mp4.ReadHandle) (interface{}, error) {
		seen++
		if h.Path[len(h.Path)-1] == mp4.BoxTypeFtyp() {
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			if f, ok := box.(*mp4.Ftyp); ok {
				brands = append(brands, string(f.MajorBrand[:]))
				for _, cb := range f.CompatibleBrands {
					brands = append(brands, string(cb.CompatibleBrand[:]))
				}
			}
		}
		if len(h.Path) <= 1 {
			return h.Expand()
		}
		return nil, nil
	}
	if _, err := mp4.ReadBoxStructure(bytes.NewReader(data), handler); err != nil {
		return nil, fault.New(fault.CodeTruncatedBox, "go-mp4 rejected structure: %v", err)
	}
	return brands, nil
}
