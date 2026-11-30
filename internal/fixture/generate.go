// Package fixture generates deterministic, fully in-memory test
// material: a multi-channel PCM WAV file, a length-prefixed RTP event
// record and optional controlled corruption. Nothing is downloaded
// and no external service is contacted.
package fixture

import (
	"encoding/binary"
	"os"
	"path/filepath"

	"mediavault/internal/rtpevent"
)

// File names inside a generated input directory.
const (
	SourceWAV   = "source.wav"
	EventsRTP   = "events.rtp"
	InputSubdir = "input"
)

// Spec configures one generated sample.
type Spec struct {
	SampleID   string
	Seed       int64
	SampleRate uint32
	Channels   uint16
	Bits       uint16
	Frames     int
	// EventCount events are spread evenly across the material.
	EventCount int
	RTPClock   uint32
}

// DefaultSpec returns the standard multi-channel demo layout.
func DefaultSpec(seed int64) Spec {
	return Spec{
		SampleID:   "sample-seed-7",
		Seed:       seed,
		SampleRate: 48000,
		Channels:   2,
		Bits:       16,
		Frames:     24000, // 0.5 s of stereo 16-bit
		EventCount: 6,
		RTPClock:   48000,
	}
}

func (s Spec) frameSize() int { return int(s.Channels) * int(s.Bits) / 8 }

// Generate writes the WAV and event record into workDir/input.
func Generate(workDir string, s Spec) (string, string, error) {
	inDir := filepath.Join(workDir, InputSubdir)
	if err := os.MkdirAll(inDir, 0o755); err != nil {
		return "", "", err
	}
	wavPath := filepath.Join(inDir, SourceWAV)
	rtpPath := filepath.Join(inDir, EventsRTP)
	if err := writeWAV(wavPath, s); err != nil {
		return "", "", err
	}
	if err := writeEvents(rtpPath, s); err != nil {
		return "", "", err
	}
	return wavPath, rtpPath, nil
}

// writeWAV emits a canonical PCM WAV whose payload is a deterministic
// LCG byte stream seeded by Spec.Seed.
func writeWAV(path string, s Spec) error {
	frameSize := s.frameSize()
	dataLen := s.Frames * frameSize
	var b []byte
	put32 := func(v uint32) {
		buf := make([]byte, 4)
		binary.LittleEndian.PutUint32(buf, v)
		b = append(b, buf...)
	}
	put16 := func(v uint16) {
		buf := make([]byte, 2)
		binary.LittleEndian.PutUint16(buf, v)
		b = append(b, buf...)
	}
	b = append(b, "RIFF"...)
	put32(uint32(36 + dataLen))
	b = append(b, "WAVE"...)
	b = append(b, "fmt "...)
	put32(16)
	put16(1)
	put16(s.Channels)
	put32(s.SampleRate)
	put32(s.SampleRate * uint32(s.Channels) * uint32(s.Bits) / 8)
	put16(uint16(frameSize))
	put16(s.Bits)
	b = append(b, "data"...)
	put32(uint32(dataLen))

	// Deterministic LCG, no math/rand global state.
	state := uint64(s.Seed)
	payload := make([]byte, dataLen)
	for i := range payload {
		state = state*6364136223846793005 + 1442695040888963407
		payload[i] = byte(state >> 33)
	}
	b = append(b, payload...)
	return os.WriteFile(path, b, 0o644)
}

// writeEvents places EventCount anchors at evenly spaced sample
// positions so every event lands exactly on a sample (zero time
// error) when the RTP clock equals the PCM sample rate.
func writeEvents(path string, s Spec) error {
	var rec []byte
	anchorTS := uint32(1000 + s.Seed)
	for i := 0; i < s.EventCount; i++ {
		// Spread events across the material while keeping the last
		// event a few samples inside the exclusive upper bound. The
		// headroom keeps every event valid even when a partial-frame
		// corruption trims the final frame.
		sample := int64(0)
		if s.EventCount > 1 {
			usable := int64(s.Frames) - 4
			sample = int64(i) * usable / int64(s.EventCount-1)
		}
		ts := anchorTS + uint32(sample) // 1 tick per sample at equal clocks
		id := eventID(i)
		pkt, err := rtpevent.EncodePacket(uint32(i), s.RTPClock, id, ts, 7)
		if err != nil {
			return err
		}
		var lenbuf [4]byte
		binary.BigEndian.PutUint32(lenbuf[:], uint32(len(pkt)))
		rec = append(rec, lenbuf[:]...)
		rec = append(rec, pkt...)
	}
	return os.WriteFile(path, rec, 0o644)
}

func eventID(i int) string {
	const digits = "0123456789"
	// Simple zero-padded id without fmt to keep generation alloc-light.
	id := []byte("evt-000")
	id[len(id)-1] = digits[i%10]
	id[len(id)-2] = digits[(i/10)%10]
	id[len(id)-3] = digits[(i/100)%10]
	return string(id)
}

// Corruption kinds supported by Corrupt.
const (
	CorruptPartialFrame = "partial-frame"
	CorruptTruncHeader  = "truncated-header"
	CorruptBadLength    = "bad-chunk-length"
)

// Corrupt mutates the generated WAV in place in a controlled way and
// returns the absolute byte offset where the damage starts.
func Corrupt(wavPath, kind string) (int64, error) {
	raw, err := os.ReadFile(wavPath)
	if err != nil {
		return 0, err
	}
	switch kind {
	case CorruptPartialFrame:
		// Keep every declared chunk length intact but drop the final
		// physical byte, so the data chunk ends one byte inside a
		// frame rather than looking like a header truncation.
		dataSizeOff := 12 + 24 + 4
		declared := binary.LittleEndian.Uint32(raw[dataSizeOff:])
		binary.LittleEndian.PutUint32(raw[4:8], declared+36-1) // RIFF size tracks the shortened payload
		binary.LittleEndian.PutUint32(raw[dataSizeOff:], declared-1)
		off := int64(len(raw) - 1)
		return off, os.WriteFile(wavPath, raw[:off], 0o644)
	case CorruptTruncHeader:
		off := int64(14)
		return off, os.WriteFile(wavPath, raw[:off], 0o644)
	case CorruptBadLength:
		// Inflate the data chunk size field (offset 40) past EOF.
		off := int64(12 + 24 + 4)
		binary.LittleEndian.PutUint32(raw[off:off+4], uint32(len(raw)*2))
		return off, os.WriteFile(wavPath, raw, 0o644)
	default:
		return 0, os.ErrInvalid
	}
}
