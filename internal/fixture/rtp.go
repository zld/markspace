package fixture

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"

	"github.com/pion/rtp"
)

// RTPPacket is one generated packet and the ground-truth fact of whether the
// generator removed it from the deliverable copy. Recovery counts compare the
// delivered stream against this record.
type RTPPacket struct {
	// Seq is the original sequence number.
	Seq uint16
	// Timestamp is the RTP media timestamp.
	Timestamp uint32
	// Offset is the packet's media time in canonical ticks, derived from
	// Timestamp and ClockRate.
	Offset int64
	// Payload is the raw RTP payload.
	Payload []byte
	// Marker is the RTP marker bit.
	Marker bool
	// Delivered reports whether the packet is present in the delivered
	// stream; removed packets model network loss.
	Delivered bool
	// Wire is the marshalled RTP packet as delivered (nil when removed).
	Wire []byte
}

// RTPStream is a generated RTP stream plus its delivery record.
type RTPStream struct {
	Track        string
	ClockRate    uint32
	FirstSeq     uint16
	PacketPeriod int64 // milliseconds
	Packets      []RTPPacket
	// ShuffleSeed controls the delivery order.
	ShuffleSeed int64
}

// DeliveredPackets returns the packets present in the delivered stream, in
// delivery order (which is shuffled relative to sequence order).
func (s *RTPStream) DeliveredPackets() []RTPPacket {
	var out []RTPPacket
	for _, p := range s.Packets {
		if p.Delivered {
			out = append(out, p)
		}
	}
	r := rand.New(rand.NewSource(s.ShuffleSeed))
	r.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out
}

// MissingSeqs returns the distinct sequence numbers the generator removed,
// sorted ascending.
func (s *RTPStream) MissingSeqs() []uint16 {
	seen := make(map[uint16]struct{})
	var out []uint16
	for _, p := range s.Packets {
		if p.Delivered {
			continue
		}
		if _, ok := seen[p.Seq]; ok {
			continue
		}
		seen[p.Seq] = struct{}{}
		out = append(out, p.Seq)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// RTPOptions configures GenerateRTP.
type RTPOptions struct {
	Track        string
	ClockRate    uint32
	FirstSeq     uint16
	PacketPeriod int64 // milliseconds, default 20
	Count        int
	Seed         int64
	// DropEvery removes the Nth packet of each period (1-based); 0 keeps
	// all packets. This is deterministic loss used by the demo.
	DropEvery int
	// DuplicateEvery duplicates every Nth packet in the delivered stream
	// (0 disables).
	DuplicateEvery int
	// ShuffleSeed shuffles the delivery order. The window must reorder.
	ShuffleSeed int64
	// WrapAfter is reserved for callers that want to start near the wrap.
	// When non-zero the first sequence is set to WrapAfter, so a stream of
	// more than ~65535 packets crosses 65535 -> 0.
	WrapAfter uint16
	// Jitter reorders packets during generation while keeping them inside
	// the delivered file; the shuffle already exercises reordering, so this
	// is a convenience flag for the fixture command.
	Jitter bool
}

// GenerateRTP builds a deterministic RTP stream. Sequence numbers may cross
// the 16-bit wrap boundary when WrapAfter is set, so the reorder window is
// exercised across a wrap.
func GenerateRTP(opts RTPOptions) (*RTPStream, error) {
	if opts.ClockRate == 0 {
		return nil, fmt.Errorf("fixture: rtp clock rate must be positive")
	}
	if opts.Count <= 0 {
		return nil, fmt.Errorf("fixture: rtp packet count must be positive")
	}
	if opts.PacketPeriod <= 0 {
		opts.PacketPeriod = 20
	}
	if opts.Track == "" {
		opts.Track = "audio:64k"
	}
	if opts.WrapAfter != 0 {
		opts.FirstSeq = opts.WrapAfter
	}
	r := rand.New(rand.NewSource(opts.Seed))
	// Timestamp stride follows the clock rate and period.
	stride := uint32(int64(opts.ClockRate) * opts.PacketPeriod / 1000)
	if stride == 0 {
		stride = 1
	}
	stream := &RTPStream{
		Track: opts.Track, ClockRate: opts.ClockRate, FirstSeq: opts.FirstSeq,
		PacketPeriod: opts.PacketPeriod, ShuffleSeed: opts.ShuffleSeed,
	}
	for i := 0; i < opts.Count; i++ {
		seq := opts.FirstSeq + uint16(i)
		ts := uint32(i) * stride
		payload := make([]byte, 160)
		for j := range payload {
			payload[j] = byte(r.Intn(256))
		}
		// Canonical ticks: one clock-rate unit is 1/ClockRate seconds.
		offset := int64(ts) * 90000 / int64(opts.ClockRate)
		pkt := &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				PayloadType:    96,
				SequenceNumber: seq,
				Timestamp:      ts,
				SSRC:           0x1234,
			},
			Payload: payload,
		}
		pkt.Marker = i == opts.Count-1
		delivered := true
		if opts.DropEvery > 0 && (i+1)%opts.DropEvery == 0 {
			delivered = false
		}
		var wire []byte
		if delivered {
			b, err := pkt.Marshal()
			if err != nil {
				return nil, err
			}
			wire = b
		}
		stream.Packets = append(stream.Packets, RTPPacket{
			Seq: seq, Timestamp: ts, Offset: offset, Payload: payload,
			Marker: pkt.Marker, Delivered: delivered, Wire: wire,
		})
	}
	if opts.DuplicateEvery > 0 {
		// Duplicate only packets that are actually delivered; a duplicate
		// of a lost packet would be a different packet, not a duplicate.
		var withDups []RTPPacket
		for i, p := range stream.Packets {
			withDups = append(withDups, p)
			if p.Delivered && (i+1)%opts.DuplicateEvery == 0 {
				withDups = append(withDups, p)
			}
		}
		stream.Packets = withDups
	}
	return stream, nil
}

// WriteRTP writes every delivered packet to a file, one length-prefixed RTP
// packet per record: a 4-byte big-endian length followed by the packet. The
// shuffle is applied so reading the file back exercises reordering.
func WriteRTP(dir, name string, stream *RTPStream) (string, error) {
	var out []byte
	delivered := make([]RTPPacket, 0, len(stream.Packets))
	for _, p := range stream.Packets {
		if p.Delivered {
			delivered = append(delivered, p)
		}
	}
	r := rand.New(rand.NewSource(stream.ShuffleSeed))
	r.Shuffle(len(delivered), func(i, j int) { delivered[i], delivered[j] = delivered[j], delivered[i] })
	for _, p := range delivered {
		out = append(out, u32(uint32(len(p.Wire)))...)
		out = append(out, p.Wire...)
	}
	return writeFile(dir, name, out)
}

// Sha256Hex returns the hex SHA-256 of data, the digest form used in cache
// metadata and manifest source summaries.
func Sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// FileSha256 reads a file and returns its hex SHA-256.
func FileSha256(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return Sha256Hex(data), nil
}

// EnsureDir creates dir if needed.
func EnsureDir(dir string) error { return os.MkdirAll(dir, 0o755) }

// JoinPath joins a fixture directory and a name.
func JoinPath(dir, name string) string { return filepath.Join(dir, name) }

// ReadRTP parses a file written by WriteRTP, returning the packets in file
// order. Parsing goes through pion/rtp so the reader validates the wire format
// rather than trusting the generator's in-memory record.
func ReadRTP(path string) ([]*rtp.Packet, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []*rtp.Packet
	for off := 0; off < len(data); {
		if len(data)-off < 4 {
			return nil, fmt.Errorf("fixture: truncated record header at %d", off)
		}
		n := int(u32val(data[off : off+4]))
		off += 4
		if n <= 0 || len(data)-off < n {
			return nil, fmt.Errorf("fixture: record length %d out of range at %d", n, off)
		}
		p := &rtp.Packet{}
		if err := p.Unmarshal(data[off : off+n]); err != nil {
			return nil, fmt.Errorf("fixture: parse rtp at %d: %w", off, err)
		}
		out = append(out, p)
		off += n
	}
	return out, nil
}

// u32val decodes a big-endian uint32.
func u32val(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}
