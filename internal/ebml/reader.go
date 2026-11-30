package ebml

// ParseBudget is the fixed scanning budget (64 MiB): no parser may consume
// more input than this, including bytes inspected while recovering.
const ParseBudget = 64 * 1024 * 1024

// Reader scans an in-memory EBML document. The kernel's fixtures are small;
// keeping bytes in memory lets every error carry a precise raw offset while
// the budget still bounds how much a fixture may contain.
type Reader struct {
	data   []byte
	used   int64
	budget int64
}

// NewReader wraps data. budget caps bytes that may be scanned; pass
// ParseBudget for the kernel default.
func NewReader(data []byte, budget int64) *Reader {
	if budget <= 0 {
		budget = ParseBudget
	}
	return &Reader{data: data, budget: budget}
}

// Used reports how many bytes the scan has counted against the budget.
func (r *Reader) Used() int64 { return r.used }

// Budget reports the configured byte budget.
func (r *Reader) Budget() int64 { return r.budget }

// Len returns the total document length in bytes.
func (r *Reader) Len() int64 { return int64(len(r.data)) }

func (r *Reader) charge(n int64) *MediaError {
	r.used += n
	if r.used > r.budget {
		return NewError(CodeBudgetExceeded, "parse", r.used, nil, false,
			"parse budget exceeded: %d > %d bytes", r.used, r.budget)
	}
	return nil
}

// frame is one active scan boundary.
type frame struct {
	end     int64 // exclusive end of the boundary
	unknown bool  // boundary itself has unknown length
}

// rootFrame bounds the whole document.
func (r *Reader) rootFrame() frame { return frame{end: int64(len(r.data)), unknown: true} }

// ScanHandler observes each element. Returning a MediaError aborts the scan.
type ScanHandler func(el *Element, depth int, path Path) *MediaError

// Parse walks the whole document depth-first, invoking h for every element.
// A known-size element is bounded exactly; an unknown-size element ends at
// the nearest known parent boundary or EOF. The first fatal error stops the
// scan and no uncertain byte is skipped.
func (r *Reader) Parse(h ScanHandler) *MediaError {
	root := r.rootFrame()
	return r.parse(root, 0, root.end, Path{}, 0, h)
}

func (r *Reader) parse(f frame, start int64, end int64, parents Path, depth int, h ScanHandler) *MediaError {
	pos := start
	for pos < end {
		el, merr := r.readHeader(pos, f, parents)
		if merr != nil {
			return merr
		}
		p := append(append(Path(nil), parents...), el.ID)
		if merr := h(el, depth, p); merr != nil {
			return merr
		}
		if isContainer(el.ID) {
			childEnd := el.BodyEnd
			if el.UnknownSize {
				childEnd = f.end
			}
			child := frame{end: childEnd, unknown: el.UnknownSize}
			if merr := r.parse(child, el.BodyOff, childEnd, p, depth+1, h); merr != nil {
				return merr
			}
		}
		if el.UnknownSize {
			// An unknown-size element consumes the rest of its frame; the
			// boundary walk above already covered those bytes.
			return nil
		}
		pos = el.BodyEnd
	}
	return nil
}

// readHeader decodes and validates one element header against frame f.
func (r *Reader) readHeader(pos int64, f frame, parents Path) (*Element, *MediaError) {
	if pos >= f.end {
		return nil, NewError(CodeTruncatedVINT, "parse", pos, parents, false,
			"expected element header at boundary end %d", f.end)
	}
	idStart := pos
	id, idw, err := DecodeElementID(r.data, pos)
	if err != nil {
		code := CodeTruncatedVINT
		if !isTruncation(err) {
			code = CodeIllegalVINT
		}
		return nil, NewError(code, "parse", idStart, parents, false, "element ID: %v", err)
	}
	pos += int64(idw)
	sz, err := DecodeVINT(r.data, pos)
	if err != nil {
		code := CodeTruncatedVINT
		if !isTruncation(err) {
			code = CodeIllegalVINT
		}
		return nil, NewError(code, "parse", pos, parents, false, "element size: %v", err)
	}
	pos += int64(sz.Width)
	if merr := r.charge(pos - idStart); merr != nil {
		return nil, merr
	}
	el := &Element{
		ID: id, Size: sz.Value, UnknownSize: sz.Unknown,
		HeaderOff: idStart, IDWidth: idw, SizeWidth: sz.Width, BodyOff: pos,
	}
	if sz.Unknown {
		// Legal only when the enclosing frame can supply an end. The unknown
		// marker must be recognized before any numeric boundary check.
		if !f.unknown {
			return nil, NewError(CodeUnknownBoundary, "parse", idStart, parents,
				false, "unknown-size element %08X cannot end inside known parent", id)
		}
		el.BodyEnd = f.end
		return el, nil
	}
	b := el.BodyOff + int64(el.Size)
	if b > f.end || b < el.BodyOff {
		return nil, NewError(CodeOutOfBounds, "parse", idStart, parents, false,
			"element %08X size %d ends at %d past boundary %d", id, el.Size, b, f.end)
	}
	el.BodyEnd = b
	return el, nil
}

// ReadBytes returns the payload of el, charging its length and rejecting
// truncated bodies.
func (r *Reader) ReadBytes(el *Element) ([]byte, *MediaError) {
	end := el.BodyEnd
	if el.UnknownSize {
		end = int64(len(r.data))
	}
	if end > int64(len(r.data)) || el.BodyOff > int64(len(r.data)) || el.BodyOff < 0 {
		return nil, NewError(CodeTruncatedBody, "parse", el.HeaderOff, nil, false,
			"element %08X payload truncated", el.ID)
	}
	if merr := r.charge(end - el.BodyOff); merr != nil {
		return nil, merr
	}
	return r.data[el.BodyOff:end], nil
}

// EnsureEOF requires every document byte to have been consumed; trailing
// bytes indicate an indeterminate boundary and are never skipped.
func (r *Reader) EnsureEOF() *MediaError {
	if r.used < int64(len(r.data)) {
		return NewError(CodeUnknownBoundary, "parse", r.used, nil, false,
			"%d unconsumed trailing bytes; boundary indeterminate",
			int64(len(r.data))-r.used)
	}
	return nil
}

func isTruncation(err error) bool {
	return err != nil && (contains(err.Error(), "truncated") ||
		contains(err.Error(), "past buffer end"))
}

func contains(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
