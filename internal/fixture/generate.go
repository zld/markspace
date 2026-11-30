// Package fixture generates self-contained, deterministic media fixtures for
// the demo. Nothing is read from disk or the network: every byte is produced
// from the seed, so two runs with the same seed are byte-identical.
package fixture

import (
	"bytes"
	"fmt"
	"math/rand"

	"github.com/abema/go-mp4"
	"github.com/pion/rtp"

	"medialint/internal/bundle"
	"medialint/internal/index"
	"medialint/internal/model"
	"medialint/internal/scan"
)

// Variant selects what defect a fixture demonstrates.
type Variant string

const (
	VariantNormal          Variant = "normal"
	VariantTruncatedTail   Variant = "truncated-tail"
	VariantCorruptUnit     Variant = "corrupt-unit"
	VariantIndexMissing    Variant = "index-missing"
	VariantDeliveryDrift   Variant = "delivery-drift"
	VariantCommitInterrupt Variant = "commit-interrupt"
)

// Case is a generated fixture plus the structures derived from it.
type Case struct {
	Name    string
	Kind    string
	Note    string
	Variant Variant
	Video   []byte
	Codec   scan.Codec
	Index   index.Index
	Bundle  bundle.Config
	// SourceDigest pins the RTP source payload per entry.
	Source []SourceRecord
	// Interrupt, when set, drives the transaction demo rather than a scan.
	Interrupt *InterruptPlan
	// RepairSource holds known-good bytes for the same offsets as Video. The
	// transaction demo rebuilds only the affected ranges from this source.
	RepairSource []byte
}

// SourceRecord is one frame's RTP provenance, generated with pion/rtp.
type SourceRecord struct {
	SSRC      uint32
	Seq       uint16
	Timestamp uint32
	Payload   []byte
	Packet    []byte
}

// InterruptPlan describes a repair that never reached commit.
type InterruptPlan struct {
	Timebase int64
	Ranges   []RepairRange
}

// RepairRange is one planned byte repair.
type RepairRange struct {
	Bytes    model.ByteRange
	Replaced []byte
}

// Timebase is the shared integer tick rate used by every fixture (90 kHz).
const Timebase = 90_000

// Generate builds the whole demo fixture set for a seed, in a fixed order.
// Every index is built from the pristine base stream, as it would be in a real
// delivery: the index was made upstream and the media arrived later. Damage
// therefore shows up both in the scan and as an index/stream disagreement.
// Cue drift is gated per sample so a defect never leaks into another sample.
func Generate(seed int64) ([]Case, error) {
	base, err := buildStream(seed, 8, 3)
	if err != nil {
		return nil, err
	}

	cases := []Case{
		{
			Name: "01-normal", Kind: "healthy", Variant: VariantNormal,
			Note:  "complete stream, consistent index and cues",
			Video: base.data, Codec: scan.CodecH264,
		},
		{
			Name: "02-truncated-tail", Kind: "damaged", Variant: VariantTruncatedTail,
			Note:  "last unit has no following start code and is not indexed",
			Video: truncateTail(base.data), Codec: scan.CodecH264,
		},
		{
			Name: "03-corrupt-unit", Kind: "damaged", Variant: VariantCorruptUnit,
			Note:  "a mid-stream NAL header is corrupted; scanning resumes at the next start code",
			Video: corruptUnit(base.data, base.frames[3].start), Codec: scan.CodecH264,
		},
		{
			Name: "04-index-missing", Kind: "damaged", Variant: VariantIndexMissing,
			Note:  "the index omits a keyframe entry that the stream contains",
			Video: base.data, Codec: scan.CodecH264,
		},
		{
			Name: "05-delivery-drift", Kind: "damaged", Variant: VariantDeliveryDrift,
			Note:  "one language pack's subtitle cue drifts outside its expected video interval",
			Video: base.data, Codec: scan.CodecH264,
		},
		{
			Name: "06-commit-interrupt", Kind: "recovery", Variant: VariantCommitInterrupt,
			Note:  "only the affected interval is rebuilt, committed only after crash recovery",
			Video: corruptUnit(base.data, base.frames[4].start), Codec: scan.CodecH264,
			// RepairSource is the pristine stream; the app slices repaired
			// bytes for the affected ranges out of it.
			RepairSource: base.data,
		},
	}

	for i := range cases {
		if err := populate(&cases[i], base, seed, i); err != nil {
			return nil, err
		}
	}
	// The missing-entry case drops one keyframe record after population so
	// the omission is a real gap against its own stream.
	dropKeyframeEntry(&cases[3])
	// The corrupt-unit case also carries an RTP source-sequence disagreement,
	// so that one damaged sample exercises scan, index-type and source checks
	// together (three distinct anomaly classes).
	tamperSourceSeq(&cases[2])

	// The repair ranges themselves are derived from the case's scan findings
	// by the app; the plan only pins the shared timebase.
	cases[5].Interrupt = &InterruptPlan{Timebase: Timebase}
	return cases, nil
}

type frameSpan struct {
	start, end int64
	key        bool
}

type builtStream struct {
	data   []byte
	frames []frameSpan
}

// buildStream writes parameter sets followed by nFrames slices and a trailing
// end-of-sequence NAL so that the final slice has a provable boundary.
func buildStream(seed int64, nFrames, gop int) (builtStream, error) {
	rng := rand.New(rand.NewSource(seed))
	var buf bytes.Buffer
	startCode := []byte{0, 0, 0, 1}

	// SPS and PPS: structurally plausible H.264 NAL headers.
	buf.Write(startCode)
	buf.Write([]byte{0x67, 0x64, 0x00, 0x1f, 0xac, 0xd9, 0x40, 0x50, 0x2f})
	buf.Write(startCode)
	buf.Write([]byte{0x68, 0xee, 0x3c, 0x80})

	var frames []frameSpan
	for i := 0; i < nFrames; i++ {
		key := i%gop == 0
		hdr := byte(0x41)
		if key {
			hdr = 0x65
		}
		payload := make([]byte, 24+rng.Intn(40))
		rng.Read(payload)
		for j := range payload {
			payload[j] |= 0x80 // keep entropy bytes non-zero and varied
		}
		start := int64(buf.Len())
		buf.Write(startCode)
		buf.WriteByte(hdr)
		buf.Write(payload)
		frames = append(frames, frameSpan{start: start, end: int64(buf.Len()), key: key})
	}
	// End-of-sequence NAL type 10.
	buf.Write(startCode)
	buf.WriteByte(0x0a)
	return builtStream{data: buf.Bytes(), frames: frames}, nil
}

// truncateTail removes the trailing end-of-sequence NAL and the final 40% of
// the last frame, so the last unit has no confirmable end.
func truncateTail(data []byte) []byte {
	cp := append([]byte(nil), data...)
	// Find the last start code before the EOS NAL.
	last := bytes.LastIndex(cp, []byte{0, 0, 0, 1})
	if last <= 0 {
		return cp
	}
	prev := bytes.LastIndex(cp[:last], []byte{0, 0, 0, 1})
	if prev <= 0 {
		return cp[:last]
	}
	cut := prev + (last-prev)/3
	if cut <= prev+4 {
		cut = prev + 4
	}
	return cp[:cut]
}

// corruptUnit sets the forbidden_zero_bit on the NAL header at off.
func corruptUnit(data []byte, off int64) []byte {
	cp := append([]byte(nil), data...)
	// off points at a start code; skip 4 bytes to the NAL header.
	idx := int(off) + 4
	if idx < len(cp) {
		cp[idx] |= 0x80
	}
	return cp
}

// populate scans the case's video and derives the index and bundle from the
// observed units, so the fixtures stay internally consistent.
func populate(c *Case, base builtStream, seed int64, salt int) error {
	sc := scan.Scan(base.data, scan.Config{Codec: c.Codec})
	c.Index = index.Index{
		Config:     &index.ConfigRecord{Kind: index.ConfigAVC, Payload: avcConfig(), Offset: 0},
		SourceSize: int64(len(c.Video)) * 4,
	}

	rng := rand.New(rand.NewSource(seed*1000 + int64(salt)))
	const ssrc = 0x45534800
	seq := uint16(100)

	for _, u := range sc.FramesList() {
		typ := index.FrameDelta
		if u.Keyframe {
			typ = index.FrameKey
		}
		payload := make([]byte, 8+rng.Intn(16))
		rng.Read(payload)
		pkt := &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				SequenceNumber: seq,
				Timestamp:      uint32(u.FrameOrdinal) * 3000,
				SSRC:           ssrc,
				PayloadType:    96,
			},
			Payload: payload,
		}
		raw, err := pkt.Marshal()
		if err != nil {
			return err
		}
		src := &index.SourceRef{
			SSRC:           ssrc,
			SequenceNumber: seq,
			Timestamp:      uint32(u.FrameOrdinal) * 3000,
			Payload:        model.ByteRange{Start: int64(seq) * 100, End: int64(seq)*100 + int64(len(payload))},
			Packet:         raw,
		}
		c.Index.Entries = append(c.Index.Entries, index.Entry{
			Ordinal: u.FrameOrdinal,
			Range:   u.Bytes(),
			Type:    typ,
			Source:  src,
			Offset:  int64(len(c.Index.Entries)) * 32,
		})
		c.Source = append(c.Source, SourceRecord{
			SSRC: ssrc, Seq: seq, Timestamp: uint32(u.FrameOrdinal) * 3000,
			Payload: payload, Packet: raw,
		})
		seq++
	}
	c.Index.SourceSize = int64(seq) * 100
	bundleScan := scan.Scan(c.Video, scan.Config{Codec: c.Codec})
	c.Bundle = bundleFor(bundleScan, seed, c.Variant == VariantDeliveryDrift)
	return nil
}

// dropKeyframeEntry removes the second keyframe index entry to create a
// missing-entry anomaly.
func dropKeyframeEntry(c *Case) {
	keys := 0
	for i := range c.Index.Entries {
		if c.Index.Entries[i].Type != index.FrameKey {
			continue
		}
		keys++
		if keys == 2 {
			c.Index.Entries = append(c.Index.Entries[:i], c.Index.Entries[i+1:]...)
			return
		}
	}
}

// tamperSourceSeq makes the index's recorded sequence number disagree with the
// RTP packet bytes, which ValidateSourceSequence does not see but the packet
// cross-check in validateSource does.
func tamperSourceSeq(c *Case) {
	for i := range c.Index.Entries {
		if c.Index.Entries[i].Source == nil {
			continue
		}
		c.Index.Entries[i].Source.SequenceNumber++
		return
	}
}

// avcConfig returns a valid high-profile avcC payload.
func avcConfig() []byte {
	rec := []byte{
		1, 100, 0x00, 31, 0xff, 0xe1, 0x00, 0x01, 0x67,
		0x01, 0x00, 0x01, 0x68,
		0xfd, 0xf8, 0xf8, 0x00,
	}
	return rec
}

// bundleFor builds language packs on the shared timebase. Every 30 video
// frames (one second at 30 fps) is one 90 kHz second; the stream is short, so
// cues are placed on the first three seconds.
func bundleFor(sc scan.Result, seed int64, drift bool) bundle.Config {
	tb, _ := model.NewTimebase(Timebase)
	frames := sc.FramesList()

	// Video segments: one per frame, each mapped to that frame's bytes.
	var segs []bundle.VideoSegment
	perFrame := model.Tick(Timebase / 30)
	for i, u := range frames {
		segs = append(segs, bundle.VideoSegment{
			Interval: model.Interval{Start: model.Tick(i) * perFrame, End: model.Tick(i+1) * perFrame},
			Bytes:    u.Bytes(),
		})
	}
	videoEnd := model.Tick(len(frames)) * perFrame

	// The German subtitle cue drifts outside its expected first-frame window
	// only in the delivery-drift sample; every other sample stays aligned.
	deSubStart := model.Tick(0)
	if drift {
		deSubStart = 3 * perFrame
	}
	langs := []bundle.Language{
		{Tag: "en-US", Tracks: []bundle.Track{
			{Kind: bundle.TrackSubtitle, Cues: []model.Interval{{Start: 0, End: perFrame}}},
			{Kind: bundle.TrackDialogue, Cues: []model.Interval{{Start: 0, End: perFrame}}},
			{Kind: bundle.TrackSound, Cues: []model.Interval{{Start: 0, End: perFrame}}},
		}},
		{Tag: "ja-JP", Tracks: []bundle.Track{
			{Kind: bundle.TrackSubtitle, Cues: []model.Interval{{Start: perFrame, End: 2 * perFrame}}},
			{Kind: bundle.TrackDialogue, Cues: []model.Interval{{Start: perFrame, End: 2 * perFrame}}},
			{Kind: bundle.TrackSound, Cues: []model.Interval{{Start: perFrame, End: 2 * perFrame}}},
		}},
		{Tag: "de-DE", Tracks: []bundle.Track{
			{Kind: bundle.TrackSubtitle, Cues: []model.Interval{{Start: deSubStart, End: deSubStart + perFrame}}},
			{Kind: bundle.TrackDialogue, Cues: []model.Interval{{Start: 0, End: perFrame}}},
			{Kind: bundle.TrackSound, Cues: []model.Interval{{Start: 0, End: perFrame}}},
		}},
	}
	// Expectations are one frame wide, matching how each language's cue is
	// placed. Only the drift sample moves a cue outside its window.
	expect := []bundle.CueExpectation{
		{Kind: bundle.TrackSubtitle, Video: model.Interval{Start: 0, End: 2 * perFrame}, Tolerance: 0},
		{Kind: bundle.TrackDialogue, Video: model.Interval{Start: 0, End: videoEnd}, Tolerance: 0},
		{Kind: bundle.TrackSound, Video: model.Interval{Start: 0, End: videoEnd}, Tolerance: 0},
	}
	_ = videoEnd
	_ = seed
	return bundle.Config{Timebase: tb, Video: segs, Languages: langs, Expectations: expect}
}

// ConfigRecordMarshal is a compile-time check that the avcC fixture parses
// with the pinned go-mp4 version.
func ConfigRecordMarshal() error {
	rec := avcConfig()
	if _, _, err := mp4.UnmarshalAny(bytes.NewReader(rec), mp4.BoxTypeAvcC(), uint64(len(rec)), mp4.Context{}); err != nil {
		return fmt.Errorf("fixture: avcC does not parse: %w", err)
	}
	return nil
}
