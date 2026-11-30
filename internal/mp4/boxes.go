package mp4

import (
	"io"

	gomp4 "github.com/abema/go-mp4"

	"mediasync/internal/mserr"
)

// boxRef records where a box lives and the path of container types leading
// to it. The path is used to distinguish (for example) a track's mdhd from a
// stray mdhd elsewhere.
type boxRef struct {
	path []string
	typ  string
	off  int64
	size int64
	// payloadOff and payloadSize bound the box payload.
	payloadOff  int64
	payloadSize int64
	ctx         gomp4.Context
}

// containers is the set of box types whose payload holds child boxes. Only
// types mediasync needs to descend into are listed; any other box is treated
// as a leaf and skipped.
var containers = map[string]bool{
	"moov": true, "trak": true, "mdia": true, "minf": true, "stbl": true,
	"edts": true, "dinf": true, "mvex": true, "moof": true, "traf": true,
	"mfra": true, "udta": true,
}

// collect walks the box structure of the whole file using go-mp4 and returns
// every box ref in file order. Structural errors are wrapped with the byte
// offset of the box that was being read when the traversal failed.
func collect(r io.ReadSeeker) ([]boxRef, error) {
	var refs []boxRef
	_, err := gomp4.ReadBoxStructure(r, func(h *gomp4.ReadHandle) (interface{}, error) {
		bi := h.BoxInfo
		if bi.Size > 1<<40 {
			return nil, mserr.New(mserr.OutOfBounds, "mp4.boxes", "box %q has implausible size %d", bi.Type.String(), bi.Size).WithByte(int64(bi.Offset))
		}
		path := make([]string, len(h.Path))
		for i, t := range h.Path {
			path[i] = t.String()
		}
		typ := bi.Type.String()
		refs = append(refs, boxRef{
			path:        path,
			typ:         typ,
			off:         int64(bi.Offset),
			size:        int64(bi.Size),
			payloadOff:  int64(bi.Offset + bi.HeaderSize),
			payloadSize: int64(bi.Size - bi.HeaderSize),
			ctx:         bi.Context,
		})
		if containers[typ] {
			if _, err := h.Expand(); err != nil {
				return nil, err
			}
		}
		return nil, nil
	})
	if err != nil {
		if _, ok := err.(*mserr.Error); ok {
			return refs, err
		}
		// The library reports generic errors; attach the nearest box
		// location so the failure is still actionable.
		var off int64
		name := "?"
		if len(refs) > 0 {
			last := refs[len(refs)-1]
			off = last.off
			name = last.typ
		}
		return refs, mserr.New(mserr.InvalidBox, "mp4.boxes",
			"box structure invalid near %q: %v", name, err).WithByte(off)
	}
	return refs, nil
}

// directChildren returns the boxes immediately inside parent. Scoping by
// byte containment, rather than by path alone, is what keeps two sibling
// trak boxes or several moof boxes apart.
func directChildren(refs []boxRef, parent boxRef) []boxRef {
	var out []boxRef
	for _, ref := range refs {
		if ref.off <= parent.off || ref.off+ref.size > parent.off+parent.size {
			continue
		}
		if ref.off == parent.payloadOff {
			// First child starts at the payload; the end bound above
			// ensures only direct children (which tile the payload) pass
			// this check.
			out = append(out, ref)
			continue
		}
		// A later direct child starts where the previous sibling ended.
		if n := len(out); n > 0 {
			prev := out[n-1]
			if ref.off == prev.off+prev.size {
				out = append(out, ref)
			}
		}
	}
	return out
}

// childrenOfType returns the direct children of parent with the given type.
func childrenOfType(refs []boxRef, parent boxRef, typ string) []boxRef {
	var out []boxRef
	for _, ref := range directChildren(refs, parent) {
		if ref.typ == typ {
			out = append(out, ref)
		}
	}
	return out
}

// first returns the first direct child of parent with the given type.
func first(refs []boxRef, parent boxRef, typ string) (boxRef, bool) {
	for _, ref := range directChildren(refs, parent) {
		if ref.typ == typ {
			return ref, true
		}
	}
	return boxRef{}, false
}

// childPath is a convenience for building lookup keys: the container path of
// a child of parent.
func childPath(parent boxRef) []string {
	return append(append([]string{}, parent.path...), parent.typ)
}

// unmarshalBox parses a leaf payload into dst using go-mp4, mapping library
// errors to a structured InvalidBox error located at the box byte offset.
func unmarshalBox(r io.ReadSeeker, ref boxRef, dst gomp4.IBox) error {
	if _, err := r.Seek(ref.payloadOff, io.SeekStart); err != nil {
		return mserr.New(mserr.InvalidBox, "mp4.unmarshal", "seek to %q: %v", ref.typ, err).WithByte(ref.off)
	}
	if _, err := gomp4.Unmarshal(r, uint64(ref.payloadSize), dst, ref.ctx); err != nil {
		return mserr.New(mserr.InvalidBox, "mp4.unmarshal", "parse %q: %v", ref.typ, err).WithByte(ref.off)
	}
	return nil
}
