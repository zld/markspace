package pipeline

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/pion/rtp"

	"mediasync/media"
)

// Scenario identifies a generated fixture family.
type Scenario string

const (
	ScenNormal    Scenario = "normal"
	ScenLateWrap  Scenario = "late_wrap"
	ScenDuplicate Scenario = "duplicate"
	ScenTruncated Scenario = "truncated"
	ScenMissing   Scenario = "missing"
)

const (
	// ClockRate is the shared RTP/media clock rate for fixtures.
	ClockRate uint32 = 48000
	// samplesPerSegment gives every fixture segment the same sample count.
	samplesPerSegment = 8
	// sampleTicks is the RTP timestamp step per sample (10ms at 48kHz).
	sampleTicks uint32 = 480
)

// FixtureSet is everything generated for one verification run.
type FixtureSet struct {
	Root     string
	Manifest map[Scenario]string // scenario -> manifest path
	// RTPOrder records the intended delivery order (segment, packet) so the
	// pipeline can reproduce late arrivals deterministically.
	RTPOrder map[Scenario][]DeliverySlot
}

// DeliverySlot is one packet delivery position: segment index then the
// packet index within that segment's RTP stream.
type DeliverySlot struct {
	Segment int
	Packet  int
}

// GenerateFixtures builds all five scenario jobs under root using seed.
func GenerateFixtures(root string, seed int64) (*FixtureSet, error) {
	fs := &FixtureSet{
		Root:     root,
		Manifest: make(map[Scenario]string),
		RTPOrder: make(map[Scenario][]DeliverySlot),
	}
	scenarios := []Scenario{ScenNormal, ScenLateWrap, ScenDuplicate, ScenTruncated, ScenMissing}
	for _, sc := range scenarios {
		rng := newLCG(seed + int64(len(sc.Name())))
		jobDir := filepath.Join(root, string(sc))
		if err := os.MkdirAll(filepath.Join(jobDir, "segments"), 0o755); err != nil {
			return nil, err
		}
		order, err := genScenario(jobDir, sc, rng)
		if err != nil {
			return nil, err
		}
		fs.Manifest[sc] = filepath.Join(jobDir, "manifest.m3u8")
		fs.RTPOrder[sc] = order
	}
	return fs, nil
}

func genScenario(jobDir string, sc Scenario, rng *lcg) ([]DeliverySlot, error) {
	const segCount = 3
	var playlistLines []string
	var order []DeliverySlot
	var segCursors []uint32

	for seg := 0; seg < segCount; seg++ {
		deltas := make([]uint32, samplesPerSegment)
		payloads := make([][]byte, samplesPerSegment)
		packets := make([]*rtp.Packet, samplesPerSegment)

		// RTP timestamps accumulate the actual VFR deltas, so the RTP clock and
		// the MP4 sample timeline describe the same time base. The late-wrap
		// scenario uses a 16-bit modular clock domain (see EngineConfig) so the
		// rollover happens with small, fully continuous forward steps.
		wrapSpan := uint64(1 << 32)
		if sc == ScenLateWrap {
			wrapSpan = 1 << 16
		}
		var rtpCursor uint32
		if seg > 0 {
			rtpCursor = segCursors[seg-1]
		}
		if sc == ScenLateWrap && seg == 2 {
			// Sit just below the 16-bit rollover; the mid-segment packets wrap.
			rtpCursor = uint32(wrapSpan) - sampleTicks*2
		}
		for i := 0; i < samplesPerSegment; i++ {
			// VFR: vary deltas +/- one tick while keeping positive durations.
			deltas[i] = sampleTicks + uint32(rng.intn(3)) - 1
			silent := seg == 1 && i >= 3 && i <= 5 // a 3-sample silence window
			payloads[i] = rng.byteFill(16+rng.intn(8), silent)
			packets[i] = &rtp.Packet{
				Header: rtp.Header{
					Version:        2,
					PayloadType:    96,
					SequenceNumber: uint16(seg*samplesPerSegment + i),
					Timestamp:      rtpCursor,
					SSRC:           4242,
				},
				Payload: payloads[i],
			}
			rtpCursor += deltas[i]
		}
		segCursors = append(segCursors, rtpCursor)

		// Duplicate scenario: segment 2 reuses segment 0's exact payloads,
		// producing content fingerprints that already exist.
		if sc == ScenDuplicate && seg == 2 {
			prev := filepath.Join(jobDir, "segments", fmt.Sprintf("seg%d.m4s", 0))
			prevSeg, err := media.ParseMP4(prev)
			if err != nil {
				return nil, err
			}
			for i := range payloads {
				payloads[i] = append([]byte(nil), prevSeg.Samples[i].Payload...)
				packets[i].Payload = payloads[i]
			}
		}

		segBase := filepath.Join(jobDir, "segments", fmt.Sprintf("seg%d", seg))
		if err := media.WriteMP4File(segBase+".m4s", media.WriteSpec{
			Timescale: ClockRate, Deltas: deltas, Payloads: payloads,
		}); err != nil {
			return nil, err
		}
		if err := media.WriteRTPStream(segBase+".rtp", packets); err != nil {
			return nil, err
		}

		durationNS := int64(0)
		for _, d := range deltas {
			durationNS += int64(d) * 1_000_000_000 / int64(ClockRate)
		}
		playlistLines = append(playlistLines,
			fmt.Sprintf("#EXTINF:%f,", float64(durationNS)/1e9),
			fmt.Sprintf("segments/seg%d.m4s", seg))
		for i := 0; i < samplesPerSegment; i++ {
			order = append(order, DeliverySlot{Segment: seg, Packet: i})
		}
	}

	// Late-wrap: hold back the first packet of the last segment and deliver
	// it after the rest of the segment. By then the watermark has advanced
	// well past the reorder window, so the held packet is a genuine late event.
	if sc == ScenLateWrap {
		base := 2 * samplesPerSegment
		held := order[base]
		order = append(append(order[:base], order[base+1:]...), held)
	}

	manifest := "#EXTM3U\n#EXT-X-TARGETDURATION:1\n"
	for _, line := range playlistLines {
		manifest += line + "\n"
	}
	manifest += "#EXT-X-ENDLIST\n"
	if err := os.WriteFile(filepath.Join(jobDir, "manifest.m3u8"),
		[]byte(manifest), 0o644); err != nil {
		return nil, err
	}

	// Missing scenario: drop the final segment's media file but keep the
	// manifest reference.
	if sc == ScenMissing {
		_ = os.Remove(filepath.Join(jobDir, "segments", "seg2.m4s"))
	}
	// Truncated scenario: cut the final segment inside its mdat payload.
	if sc == ScenTruncated {
		p := filepath.Join(jobDir, "segments", "seg2.m4s")
		if err := truncateFixtureFile(p, 5); err != nil {
			return nil, err
		}
	}
	return order, nil
}

func truncateFixtureFile(path string, drop int) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	return os.Truncate(path, info.Size()-int64(drop))
}

// Name gives a stable string used to derive per-scenario RNG seeds.
func (s Scenario) Name() string { return string(s) }
