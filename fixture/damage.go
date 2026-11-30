package fixture

// ReorderWindow is the RTP jitter-window size assumed by the pipeline. Damage
// stays inside it for the swap case and outside it for the loss case.
const ReorderWindow = 64

// applyVideoDamage injects the deterministic RTP damage for one video stream:
// an in-window duplicate, an in-window reorder and an out-of-window loss.
// It returns the (possibly resized) packet slice.
func applyVideoDamage(pkts []RTPPacket) []RTPPacket {
	pkts = Duplicate(pkts, 10)
	Swap(pkts, 20, 21)
	drop := map[int]bool{200: true, 201: true, 202: true}
	return Drop(pkts, drop)
}

// applyAudioDamage creates an out-of-window packet gap on the audio stream.
func applyAudioDamage(pkts []RTPPacket) []RTPPacket {
	drop := map[int]bool{150: true, 151: true}
	return Drop(pkts, drop)
}

// AmbiguityTarget returns the index of the RTP packet whose timestamp is
// rewritten by WrapAmbiguity: a packet close to the middle of the stream so
// both candidate wrap cycles are equally distant.
func AmbiguityTarget(pkts []RTPPacket) int {
	if len(pkts) < 2 {
		return 0
	}
	return len(pkts) / 2
}

// WrapAmbiguity rewrites one packet's timestamp so it sits exactly half a
// 32-bit modulus away from the previous accepted sample. The unwrapper must
// reject it as ambiguous, record the source offset and keep scanning.
func WrapAmbiguity(pkts []RTPPacket, idx int) {
	if idx <= 0 || idx >= len(pkts) {
		return
	}
	pkts[idx].Timestamp = pkts[idx-1].Timestamp + 0x80000000
	rebuildRaw(&pkts[idx])
}

// rebuildRaw re-encodes the length-prefixed wire form after in-place mutation.
func rebuildRaw(p *RTPPacket) {
	hdr := make([]byte, 12)
	hdr[0] = 0x80
	if p.Marker {
		hdr[1] = 0x80 | p.PT
	} else {
		hdr[1] = p.PT
	}
	hdr[2] = byte(p.Seq >> 8)
	hdr[3] = byte(p.Seq)
	hdr[4] = byte(p.Timestamp >> 24)
	hdr[5] = byte(p.Timestamp >> 16)
	hdr[6] = byte(p.Timestamp >> 8)
	hdr[7] = byte(p.Timestamp)
	hdr[8] = byte(p.SSRC >> 24)
	hdr[9] = byte(p.SSRC >> 16)
	hdr[10] = byte(p.SSRC >> 8)
	hdr[11] = byte(p.SSRC)
	raw := append(hdr, p.Payload...)
	frame := make([]byte, 4+len(raw))
	frame[0] = byte(len(raw) >> 24)
	frame[1] = byte(len(raw) >> 16)
	frame[2] = byte(len(raw) >> 8)
	frame[3] = byte(len(raw))
	copy(frame[4:], raw)
	p.Raw = frame
}
