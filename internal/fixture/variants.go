package fixture

import (
	"bytes"
	"os"
	"path/filepath"
)

// Generate writes the good, corrupt and boundary fixture sets under outRoot.
func Generate(outRoot string) error {
	payloads := make([][]byte, FrameCount)
	for i := range payloads {
		payloads[i] = framePayload(i)
	}
	if err := genGood(filepath.Join(outRoot, "good"), payloads); err != nil {
		return err
	}
	if err := genCorrupt(filepath.Join(outRoot, "corrupt"), payloads); err != nil {
		return err
	}
	return genBoundary(filepath.Join(outRoot, "boundary"), payloads)
}

// framePackets returns the two trace records carrying one frame.
func framePackets(seqBase uint16, frameIdx int, payload []byte) [][]byte {
	sizes := fragSizes(len(payload))
	ts := uint32(frameIdx) * TicksPerFrm
	var out [][]byte
	off := 0
	for i, s := range sizes {
		frag := payload[off : off+int(s)]
		out = append(out, packet(seqBase+uint16(i), uint32(frameIdx),
			uint16(i), uint16(len(sizes)), frag, ts))
		off += int(s)
	}
	return out
}

// genGood writes the clean fixture: one duplicate and one in-window swap,
// zero loss.
func genGood(dir string, payloads [][]byte) error {
	tmp := filepath.Join(os.TempDir(), "rtpregress-fixture-good.mp4")
	defer os.Remove(tmp)
	offsets, err := writeMP4(tmp, payloads)
	if err != nil {
		return err
	}
	video, err := os.ReadFile(tmp)
	if err != nil {
		return err
	}

	var recs [][]byte
	for i, p := range payloads {
		recs = append(recs, framePackets(BaseSeq+uint16(2*i), i, p)...)
	}
	// One duplicate: resend the packet at position 3 right after itself.
	recs = append(recs[:4], append([][]byte{recs[3]}, recs[4:]...)...)
	// One in-window swap: exchange positions 10 and 11.
	recs[10], recs[11] = recs[11], recs[10]

	var trace bytes.Buffer
	for _, r := range recs {
		trace.Write(r)
	}
	return writeSet(dir, video, buildManifest(payloads, offsets), trace.Bytes(), nil)
}

// genCorrupt flips one bit at the first byte of frame 3's payload in the
// MP4; the manifest keeps the original digest, so verification must report
// exactly that offset.
func genCorrupt(dir string, payloads [][]byte) error {
	tmp := filepath.Join(os.TempDir(), "rtpregress-fixture-corrupt.mp4")
	defer os.Remove(tmp)
	offsets, err := writeMP4(tmp, payloads)
	if err != nil {
		return err
	}
	video, err := os.ReadFile(tmp)
	if err != nil {
		return err
	}
	injectAt := offsets[3]
	video[injectAt] ^= 0x01

	var trace bytes.Buffer
	for i, p := range payloads {
		for _, r := range framePackets(BaseSeq+uint16(2*i), i, p) {
			trace.Write(r)
		}
	}
	return writeSet(dir, video, buildManifest(payloads, offsets), trace.Bytes(),
		&Expect{ErrorOffset: injectAt})
}

// genBoundary truncates the MP4 mid-mdat (the box walk must locate the end
// of the file) and wraps the RTP sequence space (65535 -> 0 must not count
// as reordering).
func genBoundary(dir string, payloads [][]byte) error {
	used := payloads[:3]
	tmp := filepath.Join(os.TempDir(), "rtpregress-fixture-boundary.mp4")
	defer os.Remove(tmp)
	offsets, err := writeMP4(tmp, used)
	if err != nil {
		return err
	}
	video, err := os.ReadFile(tmp)
	if err != nil {
		return err
	}
	truncated := video[:len(video)-7] // cut inside the mdat box extent

	var trace bytes.Buffer
	seq := uint16(65533) // start just below the wrap point
	for i, p := range used {
		for _, r := range framePackets(seq, i, p) {
			trace.Write(r)
			seq++
		}
	}
	return writeSet(dir, truncated, buildManifest(used, offsets), trace.Bytes(),
		&Expect{ErrorOffset: int64(len(truncated))})
}
