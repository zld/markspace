package fixture

import (
	"encoding/binary"

	"mediatrace/internal/ingest"
)

// normalEvents emits one event per item in shuffled arrival order:
//   - event for item 3 arrives after item 4 (late / out-of-order)
//   - events for item 2 and item 9 appear twice (2 duplicates)
func normalEvents(_ bool) []byte {
	type ev struct {
		seq  uint32
		item int32
		tick int64
		kind uint8
	}
	// Event clock is milliseconds; media starts at 1000 ticks/48kHz ~20.8ms.
	makeEv := func(seq uint32, item int32) ev {
		mediaTick := uint64(baseTickMXF + int(item-1)*tickStep)
		return ev{seq, item, int64(mediaTick * 1000 / 48000), 1}
	}
	var ordered []ev
	for id := int32(1); id <= itemCount; id++ {
		ordered = append(ordered, makeEv(uint32(id), id))
	}
	// Shuffle: swap items 3 and 4 so seq 3 arrives late.
	ordered[2], ordered[3] = ordered[3], ordered[2]
	var records [][]byte
	for _, e := range ordered {
		records = append(records, ingest.WriteEvent(e.seq, e.item, e.tick, e.kind))
	}
	// Duplicate two events (same seq => idempotent dedupe), appended at end.
	records = append(records, ingest.WriteEvent(2, 2, ordered[1].tick, 1))
	records = append(records, ingest.WriteEvent(9, 9, ordered[8].tick, 1))
	return ingest.WriteEventStream(records...)
}

func damagedEvents() []byte {
	good := normalEvents(false)
	// A malformed 24-byte record followed by another malformed one carrying
	// valid structural shape: resync recovers without adding logical records.
	bad := make([]byte, 24)
	bad[16] = 99 // illegal kind
	bad2 := make([]byte, 24)
	bad2[17] = 1 // nonzero reserved byte
	return append(append(good, bad...), bad2...)
}

// normalRTP emits packets for items 1-12 with:
//   - one sequence gap: seq 5 is skipped (1 missing)
//   - one duplicated packet: seq 8 sent twice (1 of the 2 duplicates)
//   - out-of-order arrival: seq 10 appears after seq 11
func normalRTP(_ bool) []byte {
	var frames [][]byte
	ssrc := uint32(0x42424242)
	seqFor := func(item int) uint16 {
		// item n maps to seq n+100; item 5 intentionally has no packet.
		return uint16(100 + item)
	}
	add := func(item int) {
		mediaTick := uint64(baseTickMXF + int(item-1)*tickStep)
		pkt, err := ingest.MarshalRTP(seqFor(item), rtpTick(mediaTick), ssrc,
			[]byte{byte(item), 0xaa, 0xbb})
		if err != nil {
			panic(err)
		}
		frames = append(frames, ingest.WriteRTPFrame(pkt))
	}
	for item := 1; item <= itemCount; item++ {
		if item == 5 {
			continue // sequence gap => missing
		}
		add(item)
	}
	// Duplicate the packet for item 8.
	add(8)
	// Swap the last two arrival positions (items 11 and 12 carry seq 111/112;
	// reorder 10 and 11 instead to keep it simple and visible).
	frames[9], frames[10] = frames[10], frames[9]
	return ingest.WriteRTPStream(frames...)
}

func damagedRTP() []byte {
	good := normalRTP(false)
	// Frame whose length prefix points beyond the stream: truncation damage.
	bad := []byte{0, 0, 1, 0xf4}
	return append(good, bad...)
}

// ensure binary stays imported when builders grow.
var _ = binary.BigEndian
