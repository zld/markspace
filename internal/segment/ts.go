// Package segment parses TS and CMAF/fMP4 segments into per-track sample
// timelines, preserving raw DTS/PTS, input timebases and sample positions.
package segment

import (
	"fmt"
	"os"

	"mediarepair/internal/model"
)

// TSPacketSize is the MPEG-TS packet size in bytes.
const TSPacketSize = 188

// MaxSegmentSize bounds a single segment file (bytes).
const MaxSegmentSize = 64 << 20

// Sample is one access unit with its raw timing and source position.
type Sample struct {
	DTS, PTS model.Instant // raw values in the track's input timebase
	Position int64         // byte offset of the sample's container in the source
	Index    int           // sample index within the track
}

// TrackData is the parsed timeline of one track.
type TrackData struct {
	TrackID string
	Source  string // source file path
	Base    model.Timebase
	Modulus uint64 // clock wrap modulus (1<<33 TS, 1<<32 RTP reference), 0 = none
	Samples []Sample
}

func readSegment(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: "segment not readable", Err: err}
	}
	if info.Size() > MaxSegmentSize {
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: fmt.Sprintf("segment exceeds %d bytes", MaxSegmentSize)}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: "segment not readable", Err: err}
	}
	return data, nil
}

// ParseTS extracts PES PTS/DTS samples from an MPEG-TS file. The file must
// be a whole number of 188-byte packets with valid sync bytes.
func ParseTS(path, trackID string) (*TrackData, error) {
	data, err := readSegment(path)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: "empty segment"}
	}
	if len(data)%TSPacketSize != 0 {
		return nil, &model.Error{Stage: model.StageParse, File: path,
			Offset: int64(len(data) - len(data)%TSPacketSize),
			Reason: fmt.Sprintf("truncated TS packet: %d trailing bytes", len(data)%TSPacketSize)}
	}
	pmtPIDs := map[uint16]bool{}
	pesPIDs := map[uint16]bool{}
	td := &TrackData{
		TrackID: trackID, Source: path,
		Base:    model.Timebase{Num: 1, Den: 90000},
		Modulus: 1 << 33,
	}
	for off := 0; off+TSPacketSize <= len(data); off += TSPacketSize {
		pkt := data[off : off+TSPacketSize]
		if pkt[0] != 0x47 {
			return nil, &model.Error{Stage: model.StageParse, File: path, Track: trackID,
				Offset: int64(off), Reason: "lost sync byte"}
		}
		pusi := pkt[1]&0x40 != 0
		pid := uint16(pkt[1]&0x1f)<<8 | uint16(pkt[2])
		afc := (pkt[3] >> 4) & 0x3
		payload := pkt[4:]
		if afc == 2 || afc == 3 { // adaptation field present
			if len(payload) == 0 || int(payload[0])+1 > len(payload) {
				return nil, &model.Error{Stage: model.StageParse, File: path, Track: trackID,
					Offset: int64(off), Reason: "bad adaptation field"}
			}
			payload = payload[1+payload[0]:]
		}
		if afc == 2 || len(payload) == 0 {
			continue
		}
		switch {
		case pid == 0 && pusi: // PAT
			for _, p := range parsePAT(payload) {
				pmtPIDs[p] = true
			}
		case pmtPIDs[pid] && pusi: // PMT
			for _, p := range parsePMT(payload) {
				pesPIDs[p] = true
			}
		case pesPIDs[pid] && pusi:
			pts, dts, ok := parsePESHeader(payload)
			if !ok {
				continue
			}
			ptsI := model.Instant{Ticks: pts, Base: td.Base}
			dtsI := model.Instant{Ticks: dts, Base: td.Base}
			td.Samples = append(td.Samples, Sample{
				DTS: dtsI, PTS: ptsI, Position: int64(off), Index: len(td.Samples),
			})
		}
	}
	if len(td.Samples) == 0 {
		return nil, &model.Error{Stage: model.StageParse, File: path, Track: trackID, Reason: "no PES samples found"}
	}
	return td, nil
}

// parsePAT returns PMT PIDs from a PAT section payload.
func parsePAT(payload []byte) []uint16 {
	if len(payload) < 1 {
		return nil
	}
	sec := payload[1+payload[0]:] // skip pointer field
	if len(sec) < 12 || sec[0] != 0x00 {
		return nil
	}
	var out []uint16
	end := 3 + int(sec[1]&0x0f)<<8 + int(sec[2]) - 4 // minus CRC
	for i := 8; i+4 <= end && i+4 <= len(sec); i += 4 {
		out = append(out, uint16(sec[i+2]&0x1f)<<8|uint16(sec[i+3]))
	}
	return out
}

// parsePMT returns elementary stream PIDs from a PMT section payload.
func parsePMT(payload []byte) []uint16 {
	if len(payload) < 1 {
		return nil
	}
	sec := payload[1+payload[0]:]
	if len(sec) < 12 || sec[0] != 0x02 {
		return nil
	}
	end := 3 + int(sec[1]&0x0f)<<8 + int(sec[2]) - 4
	progInfoLen := int(sec[10]&0x0f)<<8 | int(sec[11])
	var out []uint16
	for i := 12 + progInfoLen; i+5 <= end && i+5 <= len(sec); {
		out = append(out, uint16(sec[i+1]&0x1f)<<8|uint16(sec[i+2]))
		esInfoLen := int(sec[i+3]&0x0f)<<8 | int(sec[i+4])
		i += 5 + esInfoLen
	}
	return out
}

// parsePESHeader extracts PTS/DTS (33-bit, 90kHz) from a PES header.
func parsePESHeader(payload []byte) (pts, dts int64, ok bool) {
	if len(payload) < 9 || payload[0] != 0 || payload[1] != 0 || payload[2] != 1 {
		return 0, 0, false
	}
	flags := payload[7] >> 6
	hlen := int(payload[8])
	if flags == 0 || len(payload) < 9+hlen || hlen < 5 {
		return 0, 0, false
	}
	decode := func(b []byte) int64 {
		return int64(b[0]>>1&0x07)<<30 | int64(b[1])<<22 |
			int64(b[2]>>1&0x7f)<<15 | int64(b[3])<<7 | int64(b[4]>>1)
	}
	pts = decode(payload[9:14])
	dts = pts
	if flags == 3 && hlen >= 10 {
		dts = decode(payload[14:19])
	}
	return pts, dts, true
}
