package ingest

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"streamcheck/timeline"
)

// MetaSource is one timed-metadata sidecar with the time base of the track
// its events target (millisecond cues use 1000/1; SEI uses video ticks).
type MetaSource struct {
	Track    string
	Data     []byte
	TimeBase timeline.Rate
}

// id3Magic marks a valid ID3v2 synchronization header.
var id3Magic = []byte("ID3")

// ParseMeta scans the deterministic sidecar format. A corrupt record is
// reported with its source offset and scanning stops only when no complete
// length prefix remains.
func ParseMeta(src MetaSource, bag *timeline.ErrorBag) []timeline.TimedEvent {
	var out []timeline.TimedEvent
	pos := 0
	for pos < len(src.Data) {
		off := pos
		if pos+2 > len(src.Data) {
			bag.Add(timeline.NewError(src.Track, timeline.StageParse, "meta", int64(off), true,
				"truncated record header"))
			break
		}
		tag := src.Data[pos]
		idLen := int(src.Data[pos+1])
		pos += 2
		if pos+idLen+20 > len(src.Data) {
			bag.Add(timeline.NewError(src.Track, timeline.StageParse, "meta", int64(off), true,
				"truncated record body"))
			break
		}
		id := string(src.Data[pos : pos+idLen])
		pos += idLen
		start := int64(binary.BigEndian.Uint64(src.Data[pos:]))
		pos += 8
		end := int64(binary.BigEndian.Uint64(src.Data[pos:]))
		pos += 8
		pLen := int(binary.BigEndian.Uint32(src.Data[pos:]))
		pos += 4
		if pos+pLen > len(src.Data) {
			bag.Add(timeline.NewError(src.Track, timeline.StageParse, "meta", int64(off), true,
				"declared payload length %d exceeds sidecar", pLen))
			break
		}
		payload := append([]byte(nil), src.Data[pos:pos+pLen]...)
		pos += pLen

		kind, err := metaKind(tag)
		if err != nil {
			bag.Add(timeline.NewError(src.Track, timeline.StageParse, "meta", int64(off), true,
				"%v", err))
			continue
		}
		if kind == timeline.KindID3 && !bytes.HasPrefix(payload, id3Magic) {
			bag.Add(timeline.NewError(src.Track, timeline.StageParse, "id3", int64(off), true,
				"ID3 record missing synchronization tag"))
			continue
		}
		ev := timeline.TimedEvent{
			Kind: kind, ID: id, RawOffset: int64(off), InBounds: true,
			StartTime: timeline.Ticks{Value: start, TimeBase: src.TimeBase},
			EndTime:   timeline.Ticks{Value: end, TimeBase: src.TimeBase},
			Payload:   payload,
		}
		cs, _ := ev.StartTime.ToCommonRounded()
		ev.CommonTime = cs
		if end != 0 {
			ce, _ := ev.EndTime.ToCommonRounded()
			ev.CommonEnd = ce
		}
		out = append(out, ev)
	}
	return out
}

func metaKind(tag byte) (string, error) {
	switch tag {
	case 'S':
		return timeline.KindSubtitle, nil
	case 'C':
		return timeline.KindChapter, nil
	case 'I':
		return timeline.KindID3, nil
	case 'X':
		return timeline.KindSEI, nil
	default:
		return "", fmt.Errorf("unknown metadata tag 0x%02x", tag)
	}
}

// ParseSEIPayload extracts user-data SEI NAL units (nal_type 6) from a sample
// payload. The subset layout is the deterministic form emitted by fixture.
func ParseSEIPayload(track string, sampleOffset int64, payload []byte, bag *timeline.ErrorBag) []timeline.TimedEvent {
	var out []timeline.TimedEvent
	pos := 0
	for {
		idx := bytes.Index(payload[pos:], []byte{0, 0, 0, 1})
		if idx < 0 {
			return out
		}
		nalStart := pos + idx + 4
		if nalStart >= len(payload) {
			return out
		}
		nalType := payload[nalStart] & 0x1F
		if nalType == 6 && nalStart+2 < len(payload) {
			evOff := sampleOffset + int64(pos+idx)
			if payload[nalStart+1] != 5 {
				bag.Add(timeline.NewError(track, timeline.StageParse, "sei", evOff, true,
					"unsupported SEI payload type %d", payload[nalStart+1]))
			} else {
				pLen := int(payload[nalStart+2])
				bodyStart := nalStart + 3
				if bodyStart+pLen <= len(payload) {
					out = append(out, timeline.TimedEvent{
						Kind:      timeline.KindSEI,
						ID:        "sei-inband",
						RawOffset: evOff,
						Payload:   append([]byte(nil), payload[bodyStart:bodyStart+pLen]...),
						InBounds:  true,
					})
				}
			}
		}
		pos = nalStart
	}
}
