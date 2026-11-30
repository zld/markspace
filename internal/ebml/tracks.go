package ebml

import (
	"encoding/binary"
	"math"
	"strconv"
	"strings"
)

// Track types per Matroska.
const (
	TrackTypeVideo = 1
	TrackTypeAudio = 2
)

// TrackInfo describes one parsed TrackEntry.
type TrackInfo struct {
	Number    uint64
	UID       uint64
	Type      uint64
	CodecID   string
	Name      string
	Rate      float64
	Channels  uint64
	BitDepth  uint64
	HeaderOff int64
}

// BlockEvent is one parsed audio frame anchor with its raw offset.
type BlockEvent struct {
	Track     uint64
	ClusterTC int64  // cluster timecode in scaled ticks
	RelTC     int16  // block-relative timecode in scaled ticks
	AbsTicks  int64  // absolute time in scaled ticks
	Nanos     int64  // absolute time on the shared nanosecond clock
	Sequence  int    // ordinal of the block within its track
	HeaderOff int64  // raw offset of the enclosing element
	Frame     []byte // one encoded frame (PCM s16le in the kernel fixtures)
	Simple    bool
	Duplicate bool
}

// FrameRecord captures the structural framing of one element, independent of
// its payload. It backs the container fingerprint: reframing (e.g. an
// unknown-length segment) changes these records even when data is identical.
type FrameRecord struct {
	ID          uint32
	HeaderOff   int64
	Size        uint64
	UnknownSize bool
}

// Document is the parser output: metadata plus ordered block events.
type Document struct {
	TimecodeScale   uint64 // nanoseconds per tick (Matroska TimestampScale)
	MuxingApp       string
	WritingApp      string
	Duration        float64
	MaterialUID     string
	MetaFinger      string
	ContainerFinger string
	Tracks          []TrackInfo
	Events          []BlockEvent
	Framing         []FrameRecord
	Recovered       []MediaError // isolated, non-fatal problems
}

// containerIDs lists elements whose payload holds child elements.
var containerIDs = map[uint32]bool{
	IDEBMLHeader: true, IDSegment: true, IDSeekHead: true, IDInfo: true,
	IDTracks: true, IDTrackEntry: true, IDAudio: true, IDCluster: true,
}

func isContainer(id uint32) bool { return containerIDs[id] }

func pathHas(p Path, id uint32) bool {
	for _, x := range p {
		if x == id {
			return true
		}
	}
	return false
}

type clusterState struct {
	off int64
	tc  int64
	has bool
}

// ParseDocument scans data and extracts tracks, cluster timecodes and blocks.
// Recoverable block problems are isolated in doc.Recovered; structural
// problems return a fatal MediaError and the scan stops.
func ParseDocument(data []byte, budget int64) (*Document, *MediaError) {
	r := NewReader(data, budget)
	doc := &Document{TimecodeScale: 1_000_000}
	var (
		cluster *clusterState
		track   *TrackInfo
		seen    = map[string]int{} // track:absticks -> first sequence
		seq     = map[uint64]int{}
	)
	merr := r.Parse(func(el *Element, _ int, path Path) *MediaError {
		// Record structural framing for every element before any branching.
		doc.Framing = append(doc.Framing, FrameRecord{
			ID: el.ID, HeaderOff: el.HeaderOff, Size: el.Size,
			UnknownSize: el.UnknownSize,
		})
		// Flush a completed TrackEntry before handling any element that is
		// not nested inside one (depth-first delivery guarantees ordering).
		if track != nil && !pathHas(path, IDTrackEntry) {
			doc.Tracks = append(doc.Tracks, *track)
			track = nil
		}
		switch el.ID {
		case IDCluster:
			if isContainer(el.ID) {
				cluster = &clusterState{off: el.HeaderOff}
			}
			return nil
		case IDTrackEntry:
			// A new TrackEntry closes the previous one even though both paths
			// contain the TrackEntry ID.
			if track != nil {
				doc.Tracks = append(doc.Tracks, *track)
			}
			track = &TrackInfo{HeaderOff: el.HeaderOff, Rate: 8000, Channels: 1, BitDepth: 16}
			return nil
		}
		if isContainer(el.ID) {
			return nil
		}
		body, merr := r.ReadBytes(el)
		if merr != nil {
			return merr
		}
		switch el.ID {
		case IDTimestampScale:
			doc.TimecodeScale = uint64(parseFloat(body))
			if doc.TimecodeScale == 0 {
				doc.TimecodeScale = 1_000_000
			}
		case IDMuxingApp:
			doc.MuxingApp = string(body)
		case IDWritingApp:
			doc.WritingApp = string(body)
		case IDDuration:
			doc.Duration = parseFloat(body)
		case IDMaterialUID:
			doc.MaterialUID = string(body)
		case IDMetadataFingerprint:
			doc.MetaFinger = string(body)
		case IDContainerFingerprint:
			doc.ContainerFinger = string(body)
		case IDTimecode:
			if cluster != nil {
				cluster.tc = int64(parseUInt(body))
				cluster.has = true
			}
		case IDTrackNumber, IDTrackUID, IDTrackType, IDCodecID, IDName,
			IDSamplingFreq, IDChannels, IDBitDepth:
			if track == nil {
				return nil
			}
			switch el.ID {
			case IDTrackNumber:
				track.Number = parseUInt(body)
			case IDTrackUID:
				track.UID = parseUInt(body)
			case IDTrackType:
				track.Type = parseUInt(body)
			case IDCodecID:
				track.CodecID = string(body)
			case IDName:
				track.Name = string(body)
			case IDSamplingFreq:
				track.Rate = parseFloat(body)
			case IDChannels:
				track.Channels = parseUInt(body)
			case IDBitDepth:
				track.BitDepth = parseUInt(body)
			}
		case IDSimpleBlock, IDBlock:
			ev, merr := parseBlock(el, body, cluster, path)
			if merr != nil {
				if merr.Recoverable {
					doc.Recovered = append(doc.Recovered, *merr)
					return nil
				}
				return merr
			}
			ev.Simple = el.ID == IDSimpleBlock
			key := strconv.FormatUint(ev.Track, 10) + ":" +
				strconv.FormatInt(ev.AbsTicks, 10)
			if first, ok := seen[key]; ok {
				ev.Duplicate = true
				doc.Recovered = append(doc.Recovered, *NewError(CodeDuplicateBlock,
					"parse", el.HeaderOff, path, true,
					"duplicate block track=%d ticks=%d first-seq=%d",
					ev.Track, ev.AbsTicks, first))
			}
			seq[ev.Track]++
			ev.Sequence = seq[ev.Track]
			seen[key] = ev.Sequence
			ev.Nanos = ev.AbsTicks * int64(doc.TimecodeScale)
			doc.Events = append(doc.Events, *ev)
		}
		return nil
	})
	if merr != nil {
		return nil, merr
	}
	if track != nil {
		doc.Tracks = append(doc.Tracks, *track)
	}
	if merr := r.EnsureEOF(); merr != nil {
		return nil, merr
	}
	return doc, nil
}

// parseBlock decodes one Matroska block: track VINT, int16 relative timecode,
// flags, then a single unlaced frame (the only shape the kernel emits).
func parseBlock(el *Element, body []byte, c *clusterState, path Path) (*BlockEvent, *MediaError) {
	if len(body) < 4 {
		return nil, NewError(CodeBadBlock, "parse", el.HeaderOff, path, true,
			"block payload too short: %d bytes", len(body))
	}
	v, err := DecodeVINT(body, 0)
	if err != nil {
		return nil, NewError(CodeBadBlock, "parse", el.HeaderOff, path, true,
			"block track VINT: %v", err)
	}
	rel := int16(binary.BigEndian.Uint16(body[v.Width:]))
	frame := body[v.Width+3:]
	if len(frame) == 0 {
		return nil, NewError(CodeBadBlock, "parse", el.HeaderOff, path, true,
			"block carries no frame bytes")
	}
	if c == nil || !c.has {
		return nil, NewError(CodeMissingTimecode, "parse", el.HeaderOff, path, true,
			"block track=%d has no resolvable cluster timecode", v.Value)
	}
	abs := c.tc + int64(rel)
	return &BlockEvent{
		Track: v.Value, ClusterTC: c.tc, RelTC: rel, AbsTicks: abs,
		HeaderOff: el.HeaderOff, Frame: append([]byte(nil), frame...),
	}, nil
}

func parseUInt(b []byte) uint64 {
	var v uint64
	for _, x := range b {
		v = v<<8 | uint64(x)
	}
	return v
}

// parseFloat reads an EBML float (0, 4 or 8 bytes; 4/8 are IEEE-754).
func parseFloat(b []byte) float64 {
	switch len(b) {
	case 0:
		return 0
	case 4:
		return float64(math.Float32frombits(binary.BigEndian.Uint32(b)))
	case 8:
		return math.Float64frombits(binary.BigEndian.Uint64(b))
	default:
		return float64(parseUInt(b))
	}
}

var _ = strings.TrimSpace
