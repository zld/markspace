package archive

import (
	"crypto/sha256"
	"encoding/binary"
	"sort"
)

// BuildFixture describes one deterministic synthetic input pair.
type BuildFixture struct {
	Name        string
	Media       []byte
	MediaIntact []byte
	RTP         []byte
	RTPIntact   []byte
	MediaEvents []FixtureEvent
	RTPEvents   []FixtureEvent
	Interrupted bool
	Expect      ClipExpectation
}

// FixtureEvent is one intentionally injected transport event.
type FixtureEvent struct {
	Kind   string // "duplicate", "reorder", "drop", "truncate", "corrupt", "unknown-size"
	Offset int64
	Note   string
}

// FixtureOptions selects which generated failure families to include.
type FixtureOptions struct {
	Seed        int64
	PacketCount int
	TrackCount  int
}

// mkvBuilder emits a Matroska byte stream toy enough to exercise the scanner
// but structurally valid: EBML header, Segment with Info and Tracks, then
// Clusters whose SimpleBlocks carry real track timecodes.
type mkvBuilder struct {
	buf []byte
}

func (b *mkvBuilder) elem(id uint32, payload []byte, unknown bool) {
	b.buf = append(b.buf, encodeID(id)...)
	if unknown {
		b.buf = append(b.buf, 0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF)
	} else {
		b.buf = append(b.buf, encodeSize(uint64(len(payload)))...)
	}
	b.buf = append(b.buf, payload...)
}

func (b *mkvBuilder) master(id uint32, unknown bool, fn func()) {
	b.buf = append(b.buf, encodeID(id)...)
	b.buf = append(b.buf, encodeSize(0)...)
	begin := len(b.buf)
	fn()
	if !unknown {
		size := uint64(len(b.buf) - begin)
		copy(b.buf[begin-8:begin], encodeSize(size))
	}
}

// encodeID writes a canonical EBML ID: the leading length bits already live in
// the ID value for the small IDs, so it is emitted as its minimal byte form.
func encodeID(id uint32) []byte {
	switch {
	case id > 0xFFFFFF:
		return []byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id)}
	case id > 0xFFFF:
		return []byte{byte(id >> 16), byte(id >> 8), byte(id)}
	case id > 0xFF:
		return []byte{byte(id >> 8), byte(id)}
	default:
		return []byte{byte(id)}
	}
}

// encodeSize uses an 8-byte vint so every size occupies the same slot. That
// makes patching a master's size trivial and keeps fixtures byte-stable.
func encodeSize(size uint64) []byte {
	if size >= 1<<56 {
		panic("fixture element too large")
	}
	out := make([]byte, 8)
	binary.BigEndian.PutUint64(out, size)
	out[0] |= 0x01
	return out
}

func encodeUint(v uint64) []byte {
	n := 1
	for x := v; x > 0xFF; x >>= 8 {
		n++
	}
	out := make([]byte, n)
	for i := n - 1; i >= 0; i-- {
		out[i] = byte(v)
		v >>= 8
	}
	return out
}

func encodeString(s string) []byte { return []byte(s) }

// blockPayload lays out a SimpleBlock: track vint, relative timecode, flags,
// then the frame.
func blockPayload(track uint64, rel int16, key bool, frame []byte) []byte {
	out := append([]byte(nil), encodeTrackVint(track)...)
	out = append(out, byte(rel>>8), byte(rel))
	flags := byte(0)
	if key {
		flags |= 0x80
	}
	out = append(out, flags)
	out = append(out, frame...)
	return out
}

// encodeTrackVint writes a track number as a 1-byte EBML vint (tracks < 128).
func encodeTrackVint(track uint64) []byte {
	if track >= 0x7F {
		panic("fixture supports tracks < 127")
	}
	return []byte{0x80 | byte(track)}
}

// BuildMedia creates a complete, intact file for the given tracks/clusters.
func BuildMedia(seed int64, trackCount, clusters int, framesPerCluster int) []byte {
	if trackCount < 1 {
		trackCount = 1
	}
	if clusters < 1 {
		clusters = 1
	}
	g := newLCG(seed)
	var b mkvBuilder
	b.master(IDEBML, false, func() {
		b.elem(IDDocType, encodeString("matroska"), false)
	})
	b.master(IDSegment, false, func() {
		b.master(IDInfo, false, func() {
			b.elem(IDTimecodeScale, encodeUint(DefaultTimecodeScaleNs), false)
		})
		b.master(IDTracks, false, func() {
			for t := 1; t <= trackCount; t++ {
				num := uint64(t)
				b.master(IDTrackEntry, false, func() {
					b.elem(IDTrackNumber, encodeUint(num), false)
					b.elem(IDTrackUID, encodeUint(1000+num), false)
					b.elem(IDTrackType, encodeUint(1), false)
					b.elem(IDCodecID, encodeString("V_MPEG4/ISO/AVC"), false)
					b.elem(IDCodecPrivate, sampleAvcC(), false)
					b.elem(IDDefaultDur, encodeUint(40_000_000), false)
				})
			}
		})
		for c := 0; c < clusters; c++ {
			ticks := uint64(c * framesPerCluster * 40)
			b.master(IDCluster, false, func() {
				b.elem(IDTimecode, encodeUint(ticks), false)
				for f := 0; f < framesPerCluster; f++ {
					for t := 1; t <= trackCount; t++ {
						rel := int16(f * 40)
						frame := make([]byte, 16)
						g.fill(frame)
						b.elem(IDSimpleBlock, blockPayload(uint64(t), rel, f == 0, frame), false)
					}
				}
			})
		}
	})
	return b.buf
}

// sampleAvcC is a minimal syntactically valid avcC record (version 1, one SPS,
// one PPS) that go-mp4 can parse.
func sampleAvcC() []byte {
	return []byte{
		0x01,       // ConfigurationVersion
		0x64,       // AVCProfileIndication (High)
		0x00,       // profile_compatibility
		0x28,       // AVCLevelIndication
		0xFD,       // 111111 + LengthSizeMinusOne=1
		0xE1,       // 111 + numSPS=1
		0x00, 0x04, // SPS length
		0x67, 0x64, 0x00, 0x28,
		0x01,       // numPPS
		0x00, 0x02, // PPS length
		0x68, 0xEE,
	}
}

// lcg is a tiny deterministic PRNG so fixtures never depend on math/rand's
// implementation details.
type lcg struct{ state uint64 }

func newLCG(seed int64) *lcg {
	return &lcg{state: uint64(seed)*6364136223846793005 + 1442695040888963407}
}

func (l *lcg) next() uint64 {
	l.state = l.state*6364136223846793005 + 1442695040888963407
	return l.state
}

func (l *lcg) fill(b []byte) {
	for i := range b {
		b[i] = byte(l.next() >> 33)
	}
}

func (l *lcg) intn(n int) int {
	if n <= 0 {
		return 0
	}
	return int(l.next() >> 33 % uint64(n))
}

// BuildRTPFile records RTP packets in the length-prefixed container. Events
// (duplicate, reorder, drop) produce the exact accounting the demo prints.
func BuildRTPFile(seed int64, count int, withFaults bool) (data []byte, events []FixtureEvent) {
	g := newLCG(seed)
	if count < 8 {
		count = 8
	}
	const ssrc = uint32(0x0BADCAFE)
	var packets [][]byte
	startSeq := uint16(65000) // exercise 16-bit wrap
	for i := 0; i < count; i++ {
		p := &rtpPacketBuilder{
			ssrc: ssrc, seq: startSeq + uint16(i), ts: 90000 + uint32(i)*3600,
			payload: make([]byte, 8),
		}
		g.fill(p.payload)
		packets = append(packets, p.marshal())
	}
	if withFaults {
		// Duplicate packet 5 (append a second copy).
		events = append(events, FixtureEvent{Kind: "duplicate", Offset: 5})
		packets = insertAt(packets, 7, packets[5])
		// Swap two neighbours to create out-of-order arrival.
		if len(packets) > 12 {
			packets[10], packets[11] = packets[11], packets[10]
			events = append(events, FixtureEvent{Kind: "reorder", Offset: 10})
		}
		// Drop a consecutive run to create one loss burst.
		if len(packets) > 20 {
			packets = append(packets[:16], packets[19:]...)
			events = append(events, FixtureEvent{Kind: "drop", Offset: 16, Note: "3 packets"})
		}
	}
	var out []byte
	buf := make([]byte, 4)
	for _, p := range packets {
		binary.BigEndian.PutUint32(buf, uint32(len(p)))
		out = append(out, buf...)
		out = append(out, p...)
	}
	return out, events
}

func insertAt(s [][]byte, idx int, v []byte) [][]byte {
	if idx > len(s) {
		idx = len(s)
	}
	out := make([][]byte, 0, len(s)+1)
	out = append(out, s[:idx]...)
	out = append(out, v)
	out = append(out, s[idx:]...)
	return out
}

type rtpPacketBuilder struct {
	ssrc    uint32
	seq     uint16
	ts      uint32
	payload []byte
}

func (p *rtpPacketBuilder) marshal() []byte {
	out := make([]byte, 12, 12+len(p.payload))
	out[0] = 0x80
	out[1] = 96
	binary.BigEndian.PutUint16(out[2:4], p.seq)
	binary.BigEndian.PutUint32(out[4:8], p.ts)
	binary.BigEndian.PutUint32(out[8:12], p.ssrc)
	out = append(out, p.payload...)
	return out
}

// TruncateMedia cuts a media byte stream mid-element to produce the truncation
// fixture. The cut lands inside a SimpleBlock payload so the scanner must
// report a truncated block rather than a clean EOF.
func TruncateMedia(data []byte, cut int) ([]byte, error) {
	if cut <= 0 || cut >= len(data) {
		return nil, ErrTruncated
	}
	return append([]byte(nil), data[:cut]...), nil
}

// CorruptMedia flips bytes in a block payload region, invalidating digests
// without changing element sizes.
func CorruptMedia(data []byte, at int, n int) ([]byte, error) {
	if at < 0 || n <= 0 || at+n > len(data) {
		return nil, ErrTruncated
	}
	out := append([]byte(nil), data...)
	for i := at; i < at+n; i++ {
		out[i] ^= 0xFF
	}
	return out, nil
}

// Digest is the stable input digest used for checkpoint identity.
func Digest(parts ...[]byte) string {
	h := sha256.New()
	for _, p := range parts {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(p)))
		h.Write(n[:])
		h.Write(p)
	}
	return HashHex(h.Sum(nil))
}

// HashHex encodes a digest as lowercase hex.
func HashHex(sum []byte) string {
	const hexdigits = "0123456789abcdef"
	out := make([]byte, len(sum)*2)
	for i, b := range sum {
		out[i*2] = hexdigits[b>>4]
		out[i*2+1] = hexdigits[b&0x0F]
	}
	return string(out)
}

// SortClusters orders clusters canonically by offset.
func SortClusters(cs []ClusterInfo) {
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].Offset < cs[j].Offset })
}

// ClipExpectation lists what a fixture must provoke. It doubles as a
// self-check for the demo and the tests.
type ClipExpectation struct {
	MinAnomalyKinds int
	NeedsParse      bool
	NeedsBudget     bool
	NeedsRestore    bool
	NeedsManifest   bool
}
