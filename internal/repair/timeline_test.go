package repair

import (
	"testing"

	"github.com/pion/rtp"

	"rtrepair/internal/clock"
	merrors "rtrepair/internal/errors"
	"rtrepair/internal/model"
)

func opusPacket(source string, seq uint16, ts uint32, toc byte, off int64) *model.PacketRecord {
	return &model.PacketRecord{
		Line:      1,
		Offset:    off,
		Source:    source,
		ClockRate: 48000,
		Codec:     model.CodecOpus,
		Header:    rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: ts, SSRC: 1},
		Payload:   []byte{toc},
	}
}

func TestContinuousMonotonicTimeline(t *testing.T) {
	tl := New(DefaultConfig())
	// four 20 ms Opus frames (TOC config 4 => 0x20) at 48 kHz => 960 ticks
	for i := uint16(0); i < 4; i++ {
		tl.Packet(opusPacket("a", i, uint32(i)*960, 0x20, int64(i)*100), uint64(i), uint64(i))
	}
	entries, bounds := tl.Finish()
	if len(entries) != 4 || len(bounds) != 0 {
		t.Fatalf("entries=%d bounds=%d", len(entries), len(bounds))
	}
	for i, e := range entries {
		wantStart := clock.New(int64(i)*20, 1000)
		if e.PlayStart.Cmp(wantStart) != 0 {
			t.Fatalf("entry %d start = %s want %s", i, e.PlayStart, wantStart)
		}
		if e.PlayDuration.Cmp(clock.New(20, 1000)) != 0 {
			t.Fatalf("entry %d duration = %s", i, e.PlayDuration)
		}
		if e.BoundaryReason != "" || e.EventOffset != int64(i)*100 {
			t.Fatalf("entry %d reason/offset wrong: %+v", i, e)
		}
		if e.ExtendedSeq != uint64(i) {
			t.Fatalf("entry %d extseq = %d", i, e.ExtendedSeq)
		}
	}
	if tl.Duration().Cmp(clock.New(80, 1000)) != 0 {
		t.Fatalf("total duration = %s", tl.Duration())
	}
}

func TestExplicitSourceSwitchBoundary(t *testing.T) {
	tl := New(DefaultConfig())
	tl.Packet(opusPacket("a", 0, 0, 0x20, 10), 0, 0)
	// boundary arrives before the first packet of the new source
	tl.Boundary(merrors.ReasonSourceSwitch, "b", 250, 1)
	tl.Packet(opusPacket("b", 1, 5000, 0x20, 300), 2, 1)

	entries, bounds := tl.Finish()
	if len(bounds) != 1 || bounds[0].Kind != merrors.ReasonSourceSwitch || bounds[0].Offset != 250 {
		t.Fatalf("boundaries = %+v", bounds)
	}
	if entries[1].BoundaryReason != merrors.ReasonSourceSwitch {
		t.Fatalf("second segment reason = %q", entries[1].BoundaryReason)
	}
	// timeline stays monotonic and gapless across the switch
	if entries[1].PlayStart.Cmp(clock.New(20, 1000)) != 0 {
		t.Fatalf("post-switch start = %s", entries[1].PlayStart)
	}
}

func TestImplicitClockRewindDetected(t *testing.T) {
	tl := New(DefaultConfig())
	tl.Packet(opusPacket("a", 0, 1000, 0x20, 0), 0, 0)
	tl.Packet(opusPacket("a", 1, 1960, 0x20, 1), 1, 1)
	// timestamp jumps backwards relative to the accumulated mapping
	tl.Packet(opusPacket("a", 2, 500, 0x20, 2), 2, 2)

	entries, bounds := tl.Finish()
	if len(bounds) != 1 || bounds[0].Kind != merrors.ReasonClockRewind || bounds[0].Offset != 2 {
		t.Fatalf("bounds = %+v", bounds)
	}
	if entries[2].BoundaryReason != merrors.ReasonClockRewind {
		t.Fatalf("rewind not tagged on entry: %+v", entries[2])
	}
	// playback time must remain monotonic despite the clock going backwards
	if entries[2].PlayStart.Cmp(entries[1].PlayStart) <= 0 {
		t.Fatal("playback time not strictly monotonic across rewind")
	}
}

func TestGapReanchorsWithoutFalseRewind(t *testing.T) {
	tl := New(DefaultConfig())
	tl.Packet(opusPacket("a", 0, 1000, 0x20, 0), 0, 0)
	tl.Packet(opusPacket("a", 1, 1960, 0x20, 1), 1, 1)
	tl.AddGap(model.Gap{ExtendedSeq: 2, AtOffset: 5})
	// next packet's RTP timestamp skips the missing packet's slot
	tl.Packet(opusPacket("a", 3, 3880, 0x20, 2), 2, 3)

	_, bounds := tl.Finish()
	for _, b := range bounds {
		if b.Kind == merrors.ReasonClockRewind {
			t.Fatalf("gap produced a false rewind: %+v", b)
		}
	}
	if tl.Gaps() != 1 {
		t.Fatalf("gap count = %d", tl.Gaps())
	}
}

func TestAACExactDuration(t *testing.T) {
	tl := New(DefaultConfig())
	aac := &model.PacketRecord{
		Offset: 7, Source: "a", ClockRate: 44100, Codec: model.CodecAAC,
		Header:  rtp.Header{SequenceNumber: 0, Timestamp: 0},
		Payload: []byte{0xaf},
	}
	e := tl.Packet(aac, 0, 0)
	if e.PlayDuration.Cmp(clock.New(1024, 44100)) != 0 {
		t.Fatalf("aac duration = %s", e.PlayDuration)
	}
}

func TestDeterministicRebuild(t *testing.T) {
	build := func() []model.TimelineEntry {
		tl := New(DefaultConfig())
		tl.Packet(opusPacket("a", 0, 0, 0x20, 0), 0, 0)
		tl.Boundary(merrors.ReasonSourceSwitch, "b", 50, 1)
		tl.Packet(opusPacket("b", 1, 9000, 0x20, 60), 2, 1)
		tl.Packet(opusPacket("b", 2, 9960, 0x20, 70), 3, 2)
		es, _ := tl.Finish()
		return es
	}
	first, second := build(), build()
	for i := range first {
		if first[i].PlayStart.Cmp(second[i].PlayStart) != 0 ||
			first[i].PlayDuration.Cmp(second[i].PlayDuration) != 0 ||
			first[i].BoundaryReason != second[i].BoundaryReason ||
			first[i].EventOffset != second[i].EventOffset {
			t.Fatalf("rebuild mismatch at %d:\n%+v\n%+v", i, first[i], second[i])
		}
	}
}
