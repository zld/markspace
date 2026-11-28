package demux

import (
	"encoding/binary"
)

// synthesizeSampleEntry builds a minimal stsd sample entry for stream-derived
// inputs (MPEG-TS, RTP) that do not carry an MP4 sample description. The
// entry keeps the codec fourcc and the audio/handlers fields the muxer needs;
// it is never treated as authoritative for MP4 inputs, which copy the original
// entry bytes verbatim.
func synthesizeSampleEntry(codec string, kind Kind, timescale uint32) []byte {
	size := 86 // 8 header + 78 visual entry body
	if kind == KindAudio {
		size = 36
	}
	b := make([]byte, size)
	binary.BigEndian.PutUint32(b[0:], uint32(size))
	copy(b[4:8], codec)
	// 6 reserved bytes at 8..14 and data_reference_index at 14..16 remain 0/1.
	binary.BigEndian.PutUint16(b[14:], 1)
	if kind == KindAudio {
		binary.BigEndian.PutUint16(b[16:], 0)  // version
		binary.BigEndian.PutUint16(b[24:], 2)  // channelcount
		binary.BigEndian.PutUint16(b[26:], 16) // samplesize
		binary.BigEndian.PutUint32(b[32:], timescale<<16)
	} else {
		binary.BigEndian.PutUint16(b[24:], 0)     // width placeholder
		binary.BigEndian.PutUint16(b[26:], 0)     // height placeholder
		binary.BigEndian.PutUint32(b[28:], 1<<16) // 72 dpi
		binary.BigEndian.PutUint32(b[32:], 1<<16)
		binary.BigEndian.PutUint16(b[40:], 1)    // frame_count
		binary.BigEndian.PutUint16(b[74:], 0x18) // depth
	}
	return b
}
