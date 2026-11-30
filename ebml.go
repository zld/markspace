package archive

import (
	"bytes"
	"errors"
	"fmt"
)

// EBML element IDs interpreted by the scanner. Everything else is skipped by
// its declared size.
const (
	IDEBML          = uint32(0x1A45DFA3)
	IDDocType       = uint32(0x4282)
	IDTimecodeScale = uint32(0x2AD7B1)
	IDSegment       = uint32(0x18538067)
	IDInfo          = uint32(0x1549A966)
	IDTracks        = uint32(0x1654AE6B)
	IDTrackEntry    = uint32(0xAE)
	IDTrackNumber   = uint32(0xD7)
	IDTrackUID      = uint32(0x73C5)
	IDTrackType     = uint32(0x83)
	IDCodecID       = uint32(0x86)
	IDCodecPrivate  = uint32(0x63A2)
	IDDefaultDur    = uint32(0x23E383)
	IDCluster       = uint32(0x1F43B675)
	IDTimecode      = uint32(0xE7)
	IDSimpleBlock   = uint32(0xA3)
	IDBlockGroup    = uint32(0xA0)
	IDBlock         = uint32(0xA1)
	IDCRC32         = uint32(0xBF)
)

// DefaultMaxElementSize bounds a single element's declared payload so a hostile
// size field cannot trigger an unbounded allocation.
const DefaultMaxElementSize = 64 << 20

var ErrTruncated = errors.New("truncated input")

var (
	clusterMagic = []byte{0x1F, 0x43, 0xB6, 0x75}
	segmentMagic = []byte{0x18, 0x53, 0x80, 0x67}
)

// Track is the subset of a Matroska TrackEntry the archive needs.
type Track struct {
	Number       uint64
	UID          uint64
	Type         uint64
	CodecID      string
	CodecPrivate []byte
	DurationNs   int64
	CodecFormat  string // "avcC"/"hvcC" when configuration is recognised
	ConfigOK     bool
	ConfigError  string
}

// Block is one SimpleBlock or BlockGroup payload.
type Block struct {
	Track    uint64
	TimeNs   int64
	EndNs    int64
	Keyframe bool
	Offset   int64
	Size     int
	FrameSHA [32]byte
	Frame    []byte
	Cluster  int
	Valid    bool   // set by ValidateMedia
	Reason   string // why validation rejected the block, empty when valid
}

// ClusterInfo records the container facts used to validate a cluster as a unit
// and to recover only sane time ranges.
type ClusterInfo struct {
	Index       int
	Offset      int64
	DataStart   int64
	End         int64
	UnknownSize bool
	Truncated   bool
	StartNs     int64
	EndNs       int64
	BlockFrom   int
	BlockTo     int
	HasCRC      bool
	CRCExpected uint32
	CRCActual   uint32
	CRCOK       bool
}

// ParseResult is the scanner's complete structural view of one input part.
type ParseResult struct {
	Tracks       []Track
	Blocks       []Block
	Clusters     []ClusterInfo
	Anomalies    []AnomalyError
	Elements     int
	UnknownSized int
	TimecodeNs   uint64
	MaxTimeNs    int64
	Bytes        int64
}

type scanner struct {
	data    []byte
	maxElem int64
	part    string
	res     *ParseResult
	ticks   int64
	scale   uint64
	durs    map[uint64]int64
}

// ParseMedia scans a Matroska/WebM byte stream with the default element limit.
func ParseMedia(data []byte, part string) *ParseResult {
	return ParseMediaLimit(data, part, DefaultMaxElementSize)
}

// ParseMediaLimit is ParseMedia with an explicit single-element size limit.
func ParseMediaLimit(data []byte, part string, maxElem int64) *ParseResult {
	if maxElem <= 0 {
		maxElem = DefaultMaxElementSize
	}
	s := &scanner{
		data: data, maxElem: maxElem, part: part,
		res:   &ParseResult{TimecodeNs: DefaultTimecodeScaleNs, Bytes: int64(len(data))},
		scale: DefaultTimecodeScaleNs, durs: map[uint64]int64{},
	}
	s.walk(0, int64(len(data)), 0, nil)
	s.res.Anomalies = dedupeAnomalies(s.res.Anomalies)
	SortAnomalies(s.res.Anomalies)
	return s.res
}

// dedupeAnomalies removes exact repeats (same code, part, source, offset,
// track and interval) so a single defect is reported once. Ordering is
// canonical afterwards.
func dedupeAnomalies(in []AnomalyError) []AnomalyError {
	if len(in) < 2 {
		return in
	}
	SortAnomalies(in)
	out := in[:1]
	for _, a := range in[1:] {
		if sameAnomaly(out[len(out)-1], a) {
			continue
		}
		out = append(out, a)
	}
	return out
}

type header struct {
	id        uint32
	size      int64
	hdr       int64
	unknown   bool
	dataStart int64
}

func (s *scanner) anomaly(code ErrorCode, off int64, msg string) *AnomalyError {
	a := newAnomaly(code, StageScan, s.part, off, "media")
	a.Message = msg
	return &a
}

// readHeader decodes the element ID and size at off. done means the range is
// exhausted; a non-nil anomaly means this header is unusable.
func (s *scanner) readHeader(off, limit int64) (h header, ae *AnomalyError, done bool) {
	if off >= limit {
		return h, nil, true
	}
	first := s.data[off]
	n := vintLen(first)
	if n == 0 {
		return h, s.anomaly(CodeBadVINT, off, fmt.Sprintf("ID lead byte 0x%02x has no length marker", first)), false
	}
	if n > 4 {
		return h, s.anomaly(CodeBadVINT, off, fmt.Sprintf("ID length %d exceeds 4", n)), false
	}
	if off+int64(n) > limit {
		return h, s.anomaly(CodeTruncatedHeader, off, fmt.Sprintf("ID needs %d bytes", n)), false
	}
	var id uint32
	for i := 0; i < n; i++ {
		id = id<<8 | uint32(s.data[off+int64(i)])
	}
	sizeOff := off + int64(n)
	if sizeOff >= limit {
		return header{id: id}, s.anomaly(CodeTruncatedHeader, off, "missing size field"), false
	}
	sn := vintLen(s.data[sizeOff])
	if sn == 0 {
		return header{id: id}, s.anomaly(CodeBadVINT, sizeOff, fmt.Sprintf("size lead byte 0x%02x has no length marker", s.data[sizeOff])), false
	}
	if sizeOff+int64(sn) > limit {
		return header{id: id}, s.anomaly(CodeTruncatedHeader, off, fmt.Sprintf("size needs %d bytes", sn)), false
	}
	var sizev uint64
	for i := 0; i < sn; i++ {
		b := s.data[sizeOff+int64(i)]
		if i == 0 {
			b &= byte(0xFF >> uint(sn))
		}
		sizev = sizev<<8 | uint64(b)
	}
	h = header{id: id, hdr: int64(n + sn), dataStart: off + int64(n+sn)}
	if sizev == (uint64(1)<<(7*uint(sn)))-1 {
		h.unknown = true
		h.size = -1
		return h, nil, false
	}
	h.size = int64(sizev)
	if sizev > uint64(s.maxElem) {
		return h, s.anomaly(CodeElementTooLarge, off, fmt.Sprintf("declared size %d exceeds limit %d", sizev, s.maxElem)), false
	}
	return h, nil, false
}

func vintLen(b byte) int {
	for i := 0; i < 8; i++ {
		if b&(0x80>>uint(i)) != 0 {
			return i + 1
		}
	}
	return 0
}

func isMaster(id uint32) bool {
	switch id {
	case IDEBML, IDSegment, IDInfo, IDTracks, IDTrackEntry, IDCluster, IDBlockGroup:
		return true
	}
	return false
}

// walk parses elements in [off, limit). Structural damage is recorded as an
// anomaly and the walk resumes at the next defensible boundary; it never reads
// outside data or outside limit.
func (s *scanner) walk(off, limit int64, depth int, cl *clusterCtx) {
	if depth > 16 {
		s.res.Anomalies = append(s.res.Anomalies, *s.anomaly(CodeOutOfBounds, off, "nesting deeper than 16"))
		s.damage(cl)
		return
	}
	for off < limit {
		h, ae, done := s.readHeader(off, limit)
		if done {
			return
		}
		if ae != nil {
			s.res.Anomalies = append(s.res.Anomalies, *ae)
			s.damage(cl)
			if nx := s.nextBoundary(off+1, limit); nx > off {
				off = nx
				continue
			}
			return
		}
		s.res.Elements++
		end := h.dataStart
		if !h.unknown {
			end = h.dataStart + h.size
		}
		overrun := !h.unknown && end > limit

		if h.id == IDTrackEntry {
			if overrun {
				a := s.anomaly(CodeOutOfBounds, off, fmt.Sprintf("TrackEntry end %d exceeds bound %d", end, limit))
				s.res.Anomalies = append(s.res.Anomalies, *a)
				s.damage(cl)
				return
			}
			s.parseTrackEntry(h, end)
			off = end
			continue
		}

		if isMaster(h.id) {
			if h.unknown {
				s.res.UnknownSized++
			}
			childLimit := end
			truncated := false
			if h.unknown {
				childLimit = limit
				if h.id == IDCluster {
					childLimit = s.clusterEnd(h.dataStart, limit)
				}
			} else if overrun {
				childLimit = limit
				truncated = true
				// A truncated cluster reports its own anomaly in
				// finishCluster, with the block time interval attached, so
				// this path stays silent for clusters to avoid duplicates.
				if h.id != IDCluster {
					a := s.anomaly(CodeOutOfBounds, off, fmt.Sprintf("element end %d exceeds file bound %d", end, limit))
					a.Recoverable = false
					s.res.Anomalies = append(s.res.Anomalies, *a)
				}
			}
			if h.id == IDCluster {
				c := s.startCluster(off, h.dataStart, h.unknown)
				if truncated {
					c.damaged = true
				}
				s.walk(h.dataStart, childLimit, depth+1, c)
				s.finishCluster(c, childLimit, truncated || c.damaged)
			} else {
				s.walk(h.dataStart, childLimit, depth+1, cl)
			}
			switch {
			case h.unknown:
				off = childLimit
			case truncated:
				off = limit
			default:
				off = end
			}
			continue
		}

		// Leaf element.
		if h.unknown {
			a := s.anomaly(CodeUnknownSize, off, "unknown-length non-master element")
			s.res.Anomalies = append(s.res.Anomalies, *a)
			s.damage(cl)
			return
		}
		if overrun {
			code := CodeOutOfBounds
			if h.id == IDSimpleBlock || h.id == IDBlock {
				code = CodeTruncatedBlock
			}
			a := s.anomaly(code, off, fmt.Sprintf("element end %d exceeds file bound %d", end, limit))
			a.Recoverable = false
			s.res.Anomalies = append(s.res.Anomalies, *a)
			s.damage(cl)
			return
		}
		s.leaf(h, end, cl)
		off = end
	}
}

func (s *scanner) damage(cl *clusterCtx) {
	if cl != nil {
		cl.damaged = true
	}
}

func (s *scanner) nextBoundary(from, limit int64) int64 {
	best := int64(-1)
	for _, magic := range [][]byte{clusterMagic, segmentMagic} {
		if i := bytes.Index(s.data[from:limit], magic); i >= 0 {
			p := from + int64(i)
			if best < 0 || p < best {
				best = p
			}
		}
	}
	return best
}

func (s *scanner) clusterEnd(start, limit int64) int64 {
	if i := bytes.Index(s.data[start:limit], clusterMagic); i >= 0 {
		return start + int64(i)
	}
	return limit
}

func (s *scanner) leaf(h header, end int64, cl *clusterCtx) {
	data := s.data[h.dataStart:end]
	switch h.id {
	case IDTimecodeScale:
		if v, ok := readUint(data); ok && v > 0 && v <= 1<<40 {
			s.scale = v
			s.res.TimecodeNs = v
		}
	case IDTimecode:
		if v, ok := readUint(data); ok && v <= 1<<62 {
			s.ticks = int64(v)
			if cl != nil {
				cl.ticks = int64(v)
				cl.hasTicks = true
			}
		}
	case IDCRC32:
		if cl != nil && len(data) == 4 {
			cl.hasCRC = true
			cl.crcOff = h.dataStart
			cl.crcEnd = end
			cl.crcExp = uint32(data[0])<<24 | uint32(data[1])<<16 | uint32(data[2])<<8 | uint32(data[3])
		}
	case IDSimpleBlock:
		s.block(h, data, cl, false)
	case IDBlock:
		s.block(h, data, cl, true)
	}
}

func readUint(b []byte) (uint64, bool) {
	if len(b) == 0 || len(b) > 8 {
		return 0, false
	}
	var v uint64
	for _, x := range b {
		v = v<<8 | uint64(x)
	}
	return v, true
}

// parseTrackEntry reads the flat children of one TrackEntry.
func (s *scanner) parseTrackEntry(h header, end int64) {
	t := Track{}
	off := h.dataStart
	for off < end {
		ch, ae, done := s.readHeader(off, end)
		if done || ae != nil {
			if ae != nil {
				s.res.Anomalies = append(s.res.Anomalies, *ae)
			}
			return
		}
		if ch.unknown || ch.dataStart+ch.size > end {
			a := s.anomaly(CodeOutOfBounds, off, "TrackEntry child overruns TrackEntry")
			s.res.Anomalies = append(s.res.Anomalies, *a)
			return
		}
		val := s.data[ch.dataStart : ch.dataStart+ch.size]
		switch ch.id {
		case IDTrackNumber:
			t.Number, _ = readUint(val)
		case IDTrackUID:
			t.UID, _ = readUint(val)
		case IDTrackType:
			t.Type, _ = readUint(val)
		case IDCodecID:
			t.CodecID = string(bytes.TrimRight(val, "\x00"))
		case IDCodecPrivate:
			t.CodecPrivate = append([]byte(nil), val...)
		case IDDefaultDur:
			if v, ok := readUint(val); ok && v <= 1<<62 {
				t.DurationNs = int64(v)
			}
		}
		off = ch.dataStart + ch.size
	}
	if t.Number == 0 {
		a := s.anomaly(CodeBadBlock, h.dataStart, "TrackEntry without TrackNumber")
		s.res.Anomalies = append(s.res.Anomalies, *a)
		return
	}
	s.res.Tracks = append(s.res.Tracks, t)
	s.durs[t.Number] = t.DurationNs
}

// ValidateTracks parses avcC/hvcC CodecPrivate records with go-mp4 and records
// one anomaly per invalid configuration. It is the validate stage's codec step.
func ValidateTracks(res *ParseResult, part string) {
	if res == nil {
		return
	}
	for i := range res.Tracks {
		t := &res.Tracks[i]
		t.ConfigOK = true
		if len(t.CodecPrivate) == 0 {
			continue
		}
		format, err := ValidateCodecPrivate(t.CodecID, t.CodecPrivate)
		t.CodecFormat = format
		if err == nil {
			continue
		}
		t.ConfigOK = false
		t.ConfigError = err.Error()
		var ae *AnomalyError
		if errors.As(err, &ae) {
			ae.Track = t.Number
			ae.Part = part
			ae.Stage = StageValidate
			res.Anomalies = append(res.Anomalies, *ae)
			continue
		}
		an := newAnomaly(CodeBadCodecPrivate, StageValidate, part, 0, "codec")
		an.Track = t.Number
		an.Message = err.Error()
		an.Recoverable = true
		res.Anomalies = append(res.Anomalies, an)
	}
	SortAnomalies(res.Anomalies)
}
