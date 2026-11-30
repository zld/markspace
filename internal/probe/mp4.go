// Package probe parses MP4/CMAF segment structure with strict bounds.
// Illegal box lengths, truncated input and nesting beyond the depth limit
// are reported as fault errors carrying the ORIGINAL byte offset inside
// the probed file. Parsing reuses github.com/abema/go-mp4 for FullBox
// payloads (tfdt/tfhd/trun) while box traversal and offset bookkeeping
// stay local so no converted position ever reaches the caller.
package probe

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"os"

	"continuity/internal/fault"
)

const (
	// MaxSegmentSize bounds any single segment accepted by the library.
	MaxSegmentSize = 256 << 20 // 256 MiB
	// MaxBoxDepth bounds container nesting during traversal.
	MaxBoxDepth = 16
)

// BoxRecord is one box observed during traversal, at its file offset.
type BoxRecord struct {
	Type   string `json:"type"`
	Offset int64  `json:"offset"`
	Size   uint64 `json:"size"`
	Depth  int    `json:"depth"`
}

// SampleInfo holds the per-sample deltas actually declared by trun, so
// VFR durations come from data rather than a frame-interval assumption.
type SampleInfo struct {
	Count          int      `json:"count"`
	Durations      []uint32 `json:"durations,omitempty"`
	Timescale      uint32   `json:"timescale"`
	BaseMediaTime  uint64   `json:"base_media_time"`
	SequenceNumber uint32   `json:"sequence_number"`
	TrackID        uint32   `json:"track_id"`
}

// Fingerprint separates the media payload hash from the packaging
// structure hash. A re-mux with identical samples changes Structure but
// not Payload; either change invalidates the associated asset.
type Fingerprint struct {
	Payload   string      `json:"payload"`
	Structure string      `json:"structure"`
	Boxes     []BoxRecord `json:"boxes"`
	Sample    SampleInfo  `json:"sample"`
}

// Probe opens and parses one CMAF/MP4 segment, enforcing size and depth
// limits. All structural failures carry the original file offset.
func Probe(path string) (*Fingerprint, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fault.New(fault.KindMissing, path, -1, "probe", err)
	}
	if info.Size() > MaxSegmentSize {
		return nil, fault.New(fault.KindTooLarge, path, 0, "probe",
			fmt.Errorf("segment size %d exceeds limit %d", info.Size(), MaxSegmentSize))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fault.New(fault.KindMissing, path, -1, "probe", err)
	}
	return Parse(data, path)
}

// Parse walks an in-memory segment. file is used only for error locations.
func Parse(data []byte, file string) (*Fingerprint, error) {
	fp := &Fingerprint{}
	payloadHash := sha256.New()
	structHash := sha256.New()
	r := bytes.NewReader(data)
	records, err := walk(r, 0, uint64(len(data)), 0,
		payloadHash, structHash, &fp.Sample, file)
	if err != nil {
		return nil, err
	}
	fp.Boxes = records
	fp.Payload = fmt.Sprintf("%x", payloadHash.Sum(nil))
	fp.Structure = fmt.Sprintf("%x", structHash.Sum(nil))
	if len(fp.Boxes) == 0 {
		return nil, fault.New(fault.KindInvalidBox, file, 0, "probe",
			fmt.Errorf("no boxes found"))
	}
	return fp, nil
}

type boxHeader struct {
	typ        string
	pos        uint64
	size       uint64
	headerSize uint64
	container  bool
}

// walk traverses boxes within [start, start+length). Every fault is built
// with the absolute offset inside the original file buffer.
func walk(r *bytes.Reader, start, length uint64, depth int,
	payloadHash, structHash io.Writer, sample *SampleInfo, file string) ([]BoxRecord, error) {
	var records []BoxRecord
	pos, end := start, start+length
	if depth > MaxBoxDepth {
		return nil, fault.New(fault.KindTooDeep, file, int64(pos), "probe",
			fmt.Errorf("box nesting exceeds depth %d", MaxBoxDepth))
	}
	for pos < end {
		if end-pos < 8 {
			return nil, fault.New(fault.KindTruncated, file, int64(pos), "probe",
				fmt.Errorf("fewer than 8 bytes remain for box header"))
		}
		h, err := readHeader(r, pos, end, file)
		if err != nil {
			return nil, err
		}
		rec := BoxRecord{Type: h.typ, Offset: int64(pos), Size: h.size, Depth: depth}
		records = append(records, rec)
		writeStructRecord(structHash, rec)
		if h.size < h.headerSize || pos+h.size > end {
			return nil, fault.New(fault.KindInvalidBox, file, int64(pos), "probe",
				fmt.Errorf("box %q size %d overruns parent ending at %d",
					h.typ, h.size, end))
		}
		if err := parseKnownBox(r, h, sample, payloadHash, file); err != nil {
			return nil, err
		}
		if h.container {
			children, err := walk(r, pos+h.headerSize, h.size-h.headerSize,
				depth+1, payloadHash, structHash, sample, file)
			if err != nil {
				return nil, err
			}
			records = append(records, children...)
		} else {
			// leaf box: ensure the reader is past the payload so the next
			// sibling header is read at the correct offset
			if _, err := r.Seek(int64(pos+h.size), io.SeekStart); err != nil {
				return nil, fault.New(fault.KindTruncated, file, int64(pos), "probe", err)
			}
		}
		pos += h.size
		if _, err := r.Seek(int64(pos), io.SeekStart); err != nil {
			return nil, fault.New(fault.KindTruncated, file, int64(pos), "probe", err)
		}
	}
	return records, nil
}

func readHeader(r *bytes.Reader, pos, end uint64, file string) (*boxHeader, error) {
	var raw [16]byte
	if _, err := io.ReadFull(r, raw[:8]); err != nil {
		return nil, fault.New(fault.KindTruncated, file, int64(pos), "probe",
			fmt.Errorf("box header truncated: %v", err))
	}
	size32 := binary.BigEndian.Uint32(raw[0:4])
	typ := string(raw[4:8])
	h := &boxHeader{
		typ: typ, headerSize: 8, pos: pos,
		container: containerTypes[typ],
	}
	switch size32 {
	case 0:
		h.size = end - pos // box extends to parent EOF
	case 1:
		if end-pos < 16 {
			return nil, fault.New(fault.KindTruncated, file, int64(pos), "probe",
				fmt.Errorf("largesize box header truncated"))
		}
		if _, err := io.ReadFull(r, raw[8:16]); err != nil {
			return nil, fault.New(fault.KindTruncated, file, int64(pos), "probe", err)
		}
		h.size = binary.BigEndian.Uint64(raw[8:16])
		h.headerSize = 16
		if h.size < 16 {
			return nil, fault.New(fault.KindInvalidBox, file, int64(pos), "probe",
				fmt.Errorf("largesize box declares size %d < 16", h.size))
		}
	default:
		h.size = uint64(size32)
	}
	if h.size == 0 {
		return nil, fault.New(fault.KindInvalidBox, file, int64(pos), "probe",
			fmt.Errorf("box %q declares zero size", typ))
	}
	return h, nil
}

var containerTypes = map[string]bool{
	"moov": true, "trak": true, "mdia": true, "minf": true, "stbl": true,
	"moof": true, "traf": true, "mvex": true, "edts": true, "dinf": true,
}

// timingBoxes are the leaf boxes whose FullBox payloads go-mp4 decodes.
var timingBoxes = map[string]bool{
	"mfhd": true, "tfhd": true, "tfdt": true, "trun": true, "mdhd": true,
}

func writeStructRecord(w io.Writer, rec BoxRecord) {
	var b [8]byte
	binary.BigEndian.PutUint32(b[0:4], uint32(rec.Size))
	binary.BigEndian.PutUint32(b[4:8], uint32(rec.Depth))
	w.Write([]byte(rec.Type))
	w.Write(b[:])
}

// parseKnownBox handles the CMAF timing boxes (mfhd/tfhd/tfdt/trun) via
// go-mp4's FullBox unmarshaller, and hashes mdat payload bytes. The
// reader is positioned at the payload start on entry; leaf boxes leave
// traversal to seek back to the next sibling.
func parseKnownBox(r *bytes.Reader, h *boxHeader, sample *SampleInfo,
	payloadHash io.Writer, file string) error {
	payloadSize := h.size - h.headerSize
	switch h.typ {
	case "mdat":
		if _, err := io.CopyN(payloadHash, r, int64(payloadSize)); err != nil {
			return fault.New(fault.KindTruncated, file, int64(h.pos), "probe", err)
		}
	default:
		if timingBoxes[h.typ] {
			return unmarshalTiming(r, h, sample, file)
		}
	}
	return nil
}
