// Package fragment parses fragmented MP4 input into box, fragment, track and
// sample records that keep their original byte offsets.
//
// Parsing is fault tolerant: a corrupt fragment is isolated with a fault that
// names its stage, reason and offset, and the remaining fragments are still
// returned. Only a totally unusable input yields a fatal error.
package fragment

import (
	"avcheck/internal/audio"
	"avcheck/internal/clock"
	"avcheck/internal/fault"
	"avcheck/internal/video"
)

// Box is one parsed box with its original location.
type Box struct {
	Type       string `json:"type"`
	Path       string `json:"path"`
	Offset     int64  `json:"offset"`
	Size       int64  `json:"size"`
	HeaderSize int64  `json:"header_size"`
}

// Sample is one track sample with decode time, byte range and sync flag.
type Sample struct {
	TrackID           uint32 `json:"track_id"`
	Number            int    `json:"number"`
	DurationTicks     uint32 `json:"duration_ticks"`
	Size              uint32 `json:"size"`
	Flags             uint32 `json:"flags"`
	CompositionOffset int64  `json:"composition_offset"`
	DataOffset        int64  `json:"data_offset"`
	DecodeTimeTicks   uint64 `json:"decode_time_ticks"`
	DecodeTimeNS      int64  `json:"decode_time_ns"`
	Sync              bool   `json:"sync"`
}

// TrackFragment is one traf decoded inside a moof.
type TrackFragment struct {
	TrackID        uint32        `json:"track_id"`
	TfhdOffset     int64         `json:"tfhd_offset"`
	TfdtOffset     int64         `json:"tfdt_offset"`
	TrunOffsets    []int64       `json:"trun_offsets"`
	BaseDecodeTime uint64        `json:"base_decode_time"`
	BaseDataOffset int64         `json:"base_data_offset"`
	Samples        []Sample      `json:"samples"`
	Colors         []video.Color `json:"colors,omitempty"`

	defaultDuration uint32
	defaultSize     uint32
	defaultFlags    uint32
}

// Fragment is one moof plus the mdat that carries its sample bytes.
type Fragment struct {
	Index             int              `json:"index"`
	SequenceNumber    uint32           `json:"sequence_number"`
	SequenceOffset    int64            `json:"sequence_offset"`
	MoofOffset        int64            `json:"moof_offset"`
	MoofSize          int64            `json:"moof_size"`
	MdatOffset        int64            `json:"mdat_offset"`
	MdatPayloadOffset int64            `json:"mdat_payload_offset"`
	MdatSize          int64            `json:"mdat_size"`
	Tracks            []*TrackFragment `json:"tracks"`
	Boxes             []Box            `json:"boxes"`
}

// TrexDefaults carries the per-track defaults from the mvex/trex box.
type TrexDefaults struct {
	DescriptionIndex uint32
	Duration         uint32
	Size             uint32
	Flags            uint32
}

// TrackInfo is the initialization metadata for one track.
type TrackInfo struct {
	TrackID           uint32         `json:"track_id"`
	Timescale         uint32         `json:"timescale"`
	TimescaleOffset   int64          `json:"timescale_offset"`
	DurationTicks     uint64         `json:"duration_ticks"`
	Handler           string         `json:"handler"`
	SampleEntryType   string         `json:"sample_entry_type"`
	SampleEntryOffset int64          `json:"sample_entry_offset"`
	Width             uint16         `json:"width"`
	Height            uint16         `json:"height"`
	ChannelCount      uint16         `json:"channel_count"`
	SampleRateHz      uint32         `json:"sample_rate_hz"`
	Chnl              *audio.Chnl    `json:"chnl,omitempty"`
	ChnlOffset        int64          `json:"chnl_offset"`
	Colors            []video.Color  `json:"colors,omitempty"`
	Trex              TrexDefaults   `json:"trex"`
	Timeline          clock.Timeline `json:"-"`
	Valid             bool           `json:"valid"`
}

// Init is the parsed moov state shared by all fragments.
type Init struct {
	MovieTimescale uint32       `json:"movie_timescale"`
	Tracks         []*TrackInfo `json:"tracks"`
}

// Track returns the track with the given id, or nil.
func (in *Init) Track(id uint32) *TrackInfo {
	for _, tr := range in.Tracks {
		if tr.TrackID == id {
			return tr
		}
	}
	return nil
}

// FaultRecord is a serializable recoverable fault.
type FaultRecord struct {
	Fragment int    `json:"fragment"`
	TrackID  uint32 `json:"track_id"`
	Stage    string `json:"stage"`
	Reason   string `json:"reason"`
	Offset   int64  `json:"offset"`
	Message  string `json:"message"`
}

// Segment is the result of parsing one input file.
type Segment struct {
	Init      Init          `json:"init"`
	Fragments []*Fragment   `json:"fragments"`
	Boxes     []Box         `json:"boxes"`
	Faults    []FaultRecord `json:"faults"`
}

// recordFault appends a serializable fault.
func (s *Segment) recordFault(err error, fragment int, trackID uint32) {
	rec := FaultRecord{Fragment: fragment, TrackID: trackID, Offset: -1, Message: err.Error()}
	if fe, ok := fault.As(err); ok {
		rec.Stage = string(fe.Stage)
		rec.Reason = string(fe.Reason)
		rec.Offset = fe.Offset
	}
	s.Faults = append(s.Faults, rec)
}

// Parse reads a complete fMP4 input and returns its fragments. Corrupt
// fragments are skipped and recorded in Segment.Faults; a fatal error is
// returned only when no moov or no top-level box exists.
func Parse(data []byte) (*Segment, error) {
	if len(data) == 0 {
		return nil, fault.New(fault.StageParse, fault.ReasonTruncatedBox, 0, "input is empty")
	}
	if int64(len(data)) > MaxFileBytes {
		return nil, fault.New(fault.StageParse, fault.ReasonLengthOverflow, 0,
			"input is %d bytes, above the %d byte limit", len(data), MaxFileBytes)
	}
	seg := &Segment{}
	top, err := collectTopLevel(data, seg)
	if err != nil {
		return nil, err
	}
	if !top.hasMoov {
		return nil, fault.New(fault.StageParse, fault.ReasonMissingBox, 0,
			"no moov box was found in %d top-level boxes", len(top.boxes))
	}
	seg.Boxes = top.boxes
	fragIdx := 0
	for i := 0; i < len(top.boxes); i++ {
		b := top.boxes[i]
		if b.Type != "moof" {
			continue
		}
		mdat := findFollowingMdat(top.boxes, i)
		frag, ferr := parseFragment(data, b, mdat, fragIdx)
		if ferr != nil {
			seg.recordFault(ferr, fragIdx, 0)
			fragIdx++
			continue
		}
		seg.Fragments = append(seg.Fragments, frag)
		fragIdx++
	}
	return seg, nil
}

// MaxFileBytes bounds one input file so offsets and sizes stay sane.
const MaxFileBytes = 64 << 20

type topLevel struct {
	boxes   []Box
	hasMoov bool
}

// collectTopLevel scans top-level boxes and parses the moov init data.
func collectTopLevel(data []byte, seg *Segment) (topLevel, error) {
	var top topLevel
	off := int64(0)
	end := int64(len(data))
	for off < end {
		h, err := readHeader(data, off, end)
		if err != nil {
			// Attempt resynchronization on the next moof signature.
			next := findMoofSignature(data, off+4)
			if next < 0 {
				return top, err
			}
			seg.recordFault(err, -1, 0)
			off = next
			continue
		}
		box := Box{Type: h.typ, Path: h.typ, Offset: h.offset, Size: h.size, HeaderSize: h.headerSize}
		top.boxes = append(top.boxes, box)
		switch h.typ {
		case "moov":
			top.hasMoov = true
			if err := parseMoov(data, h, seg); err != nil {
				seg.recordFault(err, -1, 0)
			}
		}
		off = h.end
	}
	return top, nil
}

func findFollowingMdat(boxes []Box, moofIdx int) *Box {
	for i := moofIdx + 1; i < len(boxes); i++ {
		if boxes[i].Type == "mdat" {
			return &boxes[i]
		}
		if boxes[i].Type == "moof" {
			return nil
		}
	}
	return nil
}

// findMoofSignature returns the offset of the next plausible moof box at or
// after start, or -1.
func findMoofSignature(data []byte, start int64) int64 {
	for off := start; off+8 <= int64(len(data)); off++ {
		if data[off+4] != 'm' || data[off+5] != 'o' || data[off+6] != 'o' || data[off+7] != 'f' {
			continue
		}
		size := int64(beU32(data[off : off+4]))
		if size < 8 || size > MaxFragmentBytes || off+size > int64(len(data)) {
			continue
		}
		return off
	}
	return -1
}

func beU32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

// parseMoov walks the moov children and fills the init track table.
func parseMoov(data []byte, moov boxHeader, seg *Segment) error {
	return walkBoxes(data, moov.payload, moov.end, []string{"moov"}, func(h boxHeader, path []string) error {
		if h.typ == "trak" {
			tr, err := parseTrak(data, h)
			if err != nil {
				seg.Faults = append(seg.Faults, faultRecord(err, -1, 0))
				return nil
			}
			seg.Init.Tracks = append(seg.Init.Tracks, tr)
			return nil
		}
		if isContainer(h.typ) {
			return parseMoov(data, h, seg)
		}
		switch h.typ {
		case "mvhd":
			version, err := readU8(data, h.payload, h.end)
			if err != nil {
				return err
			}
			tsOff := h.payload + 12
			if version == 1 {
				tsOff = h.payload + 20
			}
			ts, err := readU32(data, tsOff, h.end)
			if err != nil {
				return err
			}
			seg.Init.MovieTimescale = ts
			return nil
		case "trak":
		case "mvex":
			return parseMvex(data, h, seg)
		}
		return nil
	})
}

func faultRecord(err error, fragment int, trackID uint32) FaultRecord {
	rec := FaultRecord{Fragment: fragment, TrackID: trackID, Offset: -1, Message: err.Error()}
	if fe, ok := fault.As(err); ok {
		rec.Stage = string(fe.Stage)
		rec.Reason = string(fe.Reason)
		rec.Offset = fe.Offset
	}
	return rec
}

func parseMvex(data []byte, mvex boxHeader, seg *Segment) error {
	return walkBoxes(data, mvex.payload, mvex.end, []string{"moov", "mvex"}, func(h boxHeader, path []string) error {
		if h.typ != "trex" {
			return nil
		}
		trackID, err := readU32(data, h.payload+4, h.end)
		if err != nil {
			return err
		}
		tr := seg.Init.Track(trackID)
		if tr == nil {
			return nil
		}
		values := make([]uint32, 4)
		for i := range values {
			v, err := readU32(data, h.payload+8+int64(i)*4, h.end)
			if err != nil {
				return err
			}
			values[i] = v
		}
		tr.Trex = TrexDefaults{DescriptionIndex: values[0], Duration: values[1], Size: values[2], Flags: values[3]}
		return nil
	})
}
