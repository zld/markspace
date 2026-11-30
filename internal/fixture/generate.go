// Package fixture generates the self-contained sample data used by the
// acceptance adapter and tests. All bytes are produced in code; no external
// media or log files are referenced. Two cases are supported: a clean normal
// stream and a boundary stream exercising wraps, duplicates, gaps, source
// switches and clock rewinds.
package fixture

import (
	"bytes"
	"os"
	"path/filepath"

	"github.com/pion/rtp"

	"rtrepair/internal/ingest"
	"rtrepair/internal/model"
	"rtrepair/internal/mp4"
)

// Case names accepted by the generator.
const (
	CaseNormal   = "normal"
	CaseBoundary = "boundary"
)

const (
	opusRate   = 48000
	opusTicks  = 960 // 20 ms Opus at 48 kHz
	chunkCount = 24  // packets per generated trace
)

// Plan is one RTP packet the generator should write, in arrival order.
type Plan struct {
	Seq       uint16
	Timestamp uint32
	Source    string
	Keyframe  bool
}

// Result reports the generated files and salient expected counts.
type Result struct {
	Dir          string
	EventsPath   string
	TracePath    string
	Packets      int
	TraceSamples int
}

// Generate writes events.log and trace.mp4 for the named case into dir.
func Generate(dir, which string) (*Result, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	plans, boundaries := buildPlans(which)

	eventsPath := filepath.Join(dir, "events.log")
	if err := writeEvents(eventsPath, plans, boundaries); err != nil {
		return nil, err
	}
	tracePath := filepath.Join(dir, "trace.mp4")
	samples := writeTraceSamples(plans)
	if err := writeTrace(tracePath, samples); err != nil {
		return nil, err
	}
	return &Result{
		Dir: dir, EventsPath: eventsPath, TracePath: tracePath,
		Packets: len(plans), TraceSamples: len(samples),
	}, nil
}

// buildPlans returns arrival-order packets and explicit boundary markers.
func buildPlans(which string) ([]Plan, []boundaryMarker) {
	switch which {
	case CaseBoundary:
		return boundaryPlans()
	default:
		return normalPlans(), nil
	}
}

type boundaryMarker struct {
	kind   model.EventKind
	source string
}

func normalPlans() []Plan {
	plans := make([]Plan, 0, chunkCount)
	for i := 0; i < chunkCount; i++ {
		plans = append(plans, Plan{
			Seq:       uint16(i),
			Timestamp: uint32(i) * opusTicks,
			Source:    "src-a",
			Keyframe:  i%6 == 0,
		})
	}
	return plans
}

// boundaryPlans deliberately includes, in a reproducible order:
//   - a 16-bit sequence wrap near 0xffff,
//   - one duplicate packet,
//   - one missing sequence finalized as a gap,
//   - an explicit source switch,
//   - an explicit clock rewind.
func boundaryPlans() ([]Plan, []boundaryMarker) {
	var plans []Plan
	var marks []boundaryMarker
	ts := uint32(0)
	add := func(seq uint16, source string, key bool) {
		plans = append(plans, Plan{Seq: seq, Timestamp: ts, Source: source, Keyframe: key})
		ts += opusTicks
	}

	// Preamble ending exactly at the 16-bit maximum so the next packet wraps.
	base := uint16(0xfffc)
	for i := uint16(0); i < 4; i++ {
		add(base+i, "src-a", i == 0)
	}
	// Wrap: next low sequence numbers belong to the next 16-bit cycle.
	add(0, "src-a", false)
	add(1, "src-a", false)
	// Duplicate of seq 1 (same sequence, fresh arrival).
	add(1, "src-a", false)
	// Gap: seq 2 is omitted; the stream jumps to seq 3 and pushes far enough
	// that the configured reorder window (16) ages the missing sequence out.
	add(3, "src-a", false)
	for i := uint16(4); i <= 20; i++ {
		add(i, "src-a", i%6 == 0)
	}
	// Explicit source switch: new source restarts its own RTP clock low.
	marks = append(marks, boundaryMarker{kind: model.KindSourceSwitch, source: "src-b"})
	ts = 500000
	add(21, "src-b", true)
	add(22, "src-b", false)
	// Explicit clock rewind marker followed by a backwards timestamp jump.
	marks = append(marks, boundaryMarker{kind: model.KindClockRewind, source: "src-b"})
	ts = 1000
	add(23, "src-b", false)
	add(24, "src-b", false)
	return plans, marks
}

// writeEvents renders the wire-format log. Boundary markers are interleaved at
// their planned arrival positions so their real byte offsets are meaningful.
func writeEvents(path string, plans []Plan, marks []boundaryMarker) error {
	var buf bytes.Buffer
	markAt := map[int]boundaryMarker{}
	// Place the source switch before packet 21 and rewind before packet 23.
	for i, p := range plans {
		switch p.Seq {
		case 21:
			if len(marks) > 0 {
				markAt[i] = marks[0]
			}
		case 23:
			if len(marks) > 1 {
				markAt[i] = marks[1]
			}
		}
	}
	for i, p := range plans {
		if m, ok := markAt[i]; ok {
			buf.WriteString(ingest.EncodeBoundary(m.kind, m.source))
			buf.WriteByte('\n')
		}
		pkt := &rtp.Packet{
			Header: rtp.Header{
				Version: 2, PayloadType: 96, SSRC: ssrcOf(p.Source),
				SequenceNumber: p.Seq, Timestamp: p.Timestamp,
			},
			// TOC config 4 => 20 ms Opus.
			Payload: []byte{0x20, 0x00, 0x00, 0x00},
		}
		raw, err := pkt.Marshal()
		if err != nil {
			return err
		}
		buf.WriteString(ingest.EncodePacket(p.Source, opusRate, model.CodecOpus, raw))
		buf.WriteByte('\n')
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

func ssrcOf(source string) uint32 {
	if source == "src-b" {
		return 2
	}
	return 1
}

// writeTraceSamples decides which packets back an MP4 sample. Duplicate
// arrivals do not create new media; every unique plan packet maps 1:1.
func writeTraceSamples(plans []Plan) []mp4.SampleSpec {
	seen := map[uint16]bool{}
	var out []mp4.SampleSpec
	for _, p := range plans {
		if seen[p.Seq] && p.Source == "src-a" {
			continue
		}
		seen[p.Seq] = true
		out = append(out, mp4.SampleSpec{
			Duration: opusTicks, Size: 4, Keyframe: p.Keyframe,
			Payload: []byte{0x20, byte(p.Seq >> 8), byte(p.Seq), 0x00},
		})
	}
	return out
}

// writeTrace emits one fragment per six samples, matching the keyframe period.
func writeTrace(path string, samples []mp4.SampleSpec) error {
	spec := mp4.TraceSpec{TrackID: 1, Timescale: opusRate, Handler: "soun"}
	const perFrag = 6
	base := uint64(0)
	for start := 0; start < len(samples); start += perFrag {
		end := start + perFrag
		if end > len(samples) {
			end = len(samples)
		}
		frag := mp4.FragmentSpec{Sequence: uint32(len(spec.Fragments) + 1), BaseTime: base, Samples: samples[start:end]}
		spec.Fragments = append(spec.Fragments, frag)
		base += uint64(end-start) * opusTicks
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	return mp4.WriteFragmented(f, spec)
}
