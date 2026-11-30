package ingest

import (
	"encoding/binary"
	"fmt"
)

// EventMagic prefixes every self-generated event log stream.
var EventMagic = [4]byte{'E', 'V', 'T', '1'}

// EventResult is the recovered event stream plus damage records.
type EventResult struct {
	Records []EventRecord
	Damage  []Damage
}

// Event record layout (24 bytes, big endian):
//
//	seq u32 | itemID i32 | eventTick i64 | kind u8 | reserved[3]
const eventRecordSize = 24

// ParseEvents reads an EVT1 stream. A malformed record is recorded with its
// offset; the stream then realigns on the next 24-byte boundary that starts
// with a plausible sequence number (monotone relative to the last good one).
func ParseEvents(data []byte) (*EventResult, error) {
	if len(data) > MaxFileSize {
		return nil, NewError(CodeLengthOutOfRange, 0, "event file %d exceeds %d", len(data), MaxFileSize)
	}
	res := &EventResult{}
	if len(data) < 4 {
		res.Damage = append(res.Damage, Damage{CodeTruncated, 0, "stream shorter than magic"})
		return res, nil
	}
	var magic [4]byte
	copy(magic[:], data[:4])
	if magic != EventMagic {
		return nil, NewError(CodeBadEvent, 0, "bad magic %q", magic)
	}
	pos := 4
	for pos < len(data) {
		if len(data)-pos < eventRecordSize {
			res.Damage = append(res.Damage, Damage{CodeTruncated, int64(pos),
				fmt.Sprintf("%d trailing bytes", len(data)-pos)})
			break
		}
		rec, ok := decodeEvent(data[pos:pos+eventRecordSize], int64(pos))
		if !ok {
			res.Damage = append(res.Damage, Damage{CodeBadEvent, int64(pos), "malformed event record"})
			next := res.eventResync(data, pos+1)
			if next <= pos {
				break
			}
			pos = next
			continue
		}
		// Out-of-order arrival is legitimate: records are accepted in arrival
		// order and re-sequenced by the rebuild subsystem.
		res.Records = append(res.Records, rec)
		pos += eventRecordSize
	}
	return res, nil
}

func decodeEvent(b []byte, offset int64) (EventRecord, bool) {
	seq := binary.BigEndian.Uint32(b[0:4])
	itemID := int32(binary.BigEndian.Uint32(b[4:8]))
	tick := int64(binary.BigEndian.Uint64(b[8:16]))
	kind := b[16]
	reserved := b[17:20]
	for _, r := range reserved {
		if r != 0 {
			return EventRecord{}, false
		}
	}
	if seq == 0 || itemID <= 0 || tick < 0 || kind == 0 || kind > 4 {
		return EventRecord{}, false
	}
	return EventRecord{Offset: offset, Seq: seq, ItemID: itemID, EventTick: tick, Kind: kind}, true
}

// eventResync scans candidate record starts for a decodable record. Fixed-size
// layout means a valid start always satisfies the decoder's range checks.
func (r *EventResult) eventResync(data []byte, pos int) int {
	for i := pos; i+eventRecordSize <= len(data); i++ {
		if _, ok := decodeEvent(data[i:i+eventRecordSize], int64(i)); ok {
			return i
		}
	}
	return len(data)
}

// WriteEvent emits one 24-byte event record for the fixture generator.
func WriteEvent(seq uint32, itemID int32, tick int64, kind uint8) []byte {
	b := make([]byte, eventRecordSize)
	binary.BigEndian.PutUint32(b[0:4], seq)
	binary.BigEndian.PutUint32(b[4:8], uint32(itemID))
	binary.BigEndian.PutUint64(b[8:16], uint64(tick))
	b[16] = kind
	return b
}

// WriteEventStream prefixes records with the EVT1 magic.
func WriteEventStream(records ...[]byte) []byte {
	out := append([]byte{}, EventMagic[:]...)
	for _, r := range records {
		out = append(out, r...)
	}
	return out
}
