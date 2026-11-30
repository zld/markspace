// Package boundary maps RTP sequence numbers and timestamps onto the unified
// integer media timeline across clock wraparound and source switches.
//
// Every transition opens a new epoch. An epoch keeps both the raw RTP
// timestamp and the input offset at which it began, plus the exact mapping
// between the raw 32-bit clock and the unified 64-bit media ticks. No
// missing media is ever guessed: when a mapping is absent or an expansion
// overflows, a structured error carrying the input offset and stage is
// returned instead.
package boundary

import (
	"errors"

	"mediad/internal/clock"
	"mediad/internal/model"
)

// HalfRTPRange is half of the 32-bit RTP timestamp modulus. A signed delta
// beyond this magnitude cannot be a normal in-stream jump and therefore
// indicates a wraparound (or a source switch handled explicitly).
const HalfRTPRange int64 = 1 << 31

// ErrNoEpoch and ErrUnknownSSRC mark mapping failures the caller must turn
// into rtcp/boundary anomalies.
var (
	ErrNoEpoch     = errors.New("boundary: no epoch established for track")
	ErrUnknownSSRC = errors.New("boundary: unknown source SSRC, no epoch mapping")
)

// Epoch is one continuous clock domain of one track. A source switch or a
// reset always starts a new epoch; raw clock wraparound stays inside an
// epoch and only advances the wrap counter.
type Epoch struct {
	Index       int
	TrackID     uint32
	SourceSSRC  uint32
	StartOffset int64 // raw input offset at which the epoch began
	StartRawTS  uint32

	// BaseUnified is the media tick assigned to StartRawTS. Epochs are
	// chained so the unified timeline never jumps backwards at a switch.
	BaseUnified clock.MediaTick
	Scale       clock.Rational

	// WrapCount is the number of 32-bit wraparounds expanded within this
	// epoch; raw 0 after wrap maps one modulus above the previous span.
	WrapCount int
	LastRawTS uint32
	LastExpTS int64 // expanded (wraparound-aware) RTP clock value
}

// Resolved is the fully mapped position of one RTP packet.
type Resolved struct {
	Epoch        *Epoch
	ExpandedTS   int64           // wraparound-aware RTP clock, same units as raw
	UnifiedTS    clock.MediaTick // position on the shared integer timeline
	RawTS        uint32          // original RTP timestamp, preserved
	RawOffset    int64           // original input offset, preserved
	WrapHappened bool
}

// SwitchEvent records the old->new mapping at an explicit source switch.
type SwitchEvent struct {
	TrackID       uint32
	FromSSRC      uint32
	ToSSRC        uint32
	InputOffset   int64
	PrevUnifiedTS clock.MediaTick
	NewEpochIndex int
	NewRawTS      uint32
}

// Mapper owns the epoch chain for one track.
type Mapper struct {
	trackID uint32
	scale   clock.Rational
	current *Epoch
	bySSRC  map[uint32]*Epoch // latest epoch per source, for RTCP lookups

	// tip is the highest unified tick already assigned; the next epoch
	// chains from it so switches never rewind the shared timeline.
	tip clock.MediaTick
}

// NewMapper builds a mapper using scale to convert the track's RTP clock
// rate into the unified media rate.
func NewMapper(trackID uint32, scale clock.Rational) (*Mapper, error) {
	if !scale.Valid() {
		return nil, model.NewError(model.StageBoundary, clock.ErrInvalidScale.Error(), clock.ErrInvalidScale)
	}
	return &Mapper{
		trackID: trackID,
		scale:   scale,
		bySSRC:  make(map[uint32]*Epoch),
	}, nil
}

// Begin establishes the first epoch for the track. It must be called once
// before Resolve.
func (m *Mapper) Begin(ssrc uint32, rawTS uint32, offset int64) (*Epoch, error) {
	if m.current != nil {
		return nil, model.NewOffsetError(model.StageBoundary, offset,
			"Begin called after an epoch already exists", nil)
	}
	e := &Epoch{
		Index:       0,
		TrackID:     m.trackID,
		SourceSSRC:  ssrc,
		StartOffset: offset,
		StartRawTS:  rawTS,
		BaseUnified: 0,
		Scale:       m.scale,
		LastRawTS:   rawTS,
	}
	m.current = e
	m.bySSRC[ssrc] = e
	return e, nil
}

// SwitchSource closes the current epoch and opens a new one for ssrc,
// chaining the unified timeline at the current tip. The old->new mapping is
// returned for the manifest.
func (m *Mapper) SwitchSource(ssrc uint32, rawTS uint32, offset int64) (*SwitchEvent, error) {
	if m.current == nil {
		return nil, model.NewOffsetError(model.StageBoundary, offset, ErrNoEpoch.Error(), ErrNoEpoch)
	}
	if ssrc == m.current.SourceSSRC {
		return nil, model.NewOffsetError(model.StageBoundary, offset,
			"SwitchSource called with the same SSRC", nil)
	}
	prev := m.current
	ev := &SwitchEvent{
		TrackID:       m.trackID,
		FromSSRC:      prev.SourceSSRC,
		ToSSRC:        ssrc,
		InputOffset:   offset,
		PrevUnifiedTS: m.tip,
		NewEpochIndex: prev.Index + 1,
		NewRawTS:      rawTS,
	}
	e := &Epoch{
		Index:       prev.Index + 1,
		TrackID:     m.trackID,
		SourceSSRC:  ssrc,
		StartOffset: offset,
		StartRawTS:  rawTS,
		BaseUnified: m.tip,
		Scale:       m.scale,
		LastRawTS:   rawTS,
	}
	m.current = e
	m.bySSRC[ssrc] = e
	return ev, nil
}

// Resolve maps one packet's raw RTP timestamp to the unified timeline,
// expanding 32-bit wraparound continuously inside the current epoch.
func (m *Mapper) Resolve(ssrc uint32, rawTS uint32, offset int64) (*Resolved, error) {
	if m.current == nil {
		return nil, model.NewOffsetError(model.StageBoundary, offset, ErrNoEpoch.Error(), ErrNoEpoch)
	}
	if ssrc != m.current.SourceSSRC {
		return nil, model.NewOffsetError(model.StageBoundary, offset, ErrUnknownSSRC.Error(), ErrUnknownSSRC)
	}
	e := m.current

	// Modular signed delta over the 32-bit RTP clock. When the raw counter
	// wraps past 0, the uint32 subtraction already yields the correct
	// forward distance (e.g. last=0xFFFFFFF8, raw=8 -> delta 16), so the
	// expanded clock is simply last+delta. The wrap itself is detected by
	// the raw value numerically decreasing and counted for RTCP lookups.
	delta := int64(int32(rawTS - e.LastRawTS))
	wrapped := rawTS < e.LastRawTS
	if wrapped {
		e.WrapCount++
	}
	expanded := e.LastExpTS + delta
	if expanded < 0 {
		return nil, model.NewOffsetError(model.StageBoundary, offset,
			clock.ErrOverflow.Error(), clock.ErrOverflow)
	}
	e.LastRawTS = rawTS
	e.LastExpTS = expanded
	return m.finish(e, rawTS, offset, wrapped, expanded)
}

// finish converts an expanded raw-clock value (already relative to the
// epoch's start raw timestamp) to a unified tick and advances the tip.
func (m *Mapper) finish(e *Epoch, rawTS uint32, offset int64, wrapped bool, expanded int64) (*Resolved, error) {
	unified, err := m.mapTicks(e, expanded)
	if err != nil {
		return nil, model.NewOffsetError(model.StageBoundary, offset, err.Error(), err)
	}
	if unified > m.tip {
		m.tip = unified
	}
	return &Resolved{
		Epoch: e, ExpandedTS: expanded, UnifiedTS: unified,
		RawTS: rawTS, RawOffset: offset, WrapHappened: wrapped,
	}, nil
}

// mapTicks converts raw clock ticks relative to the epoch start to unified
// media ticks and chains them after the epoch's base.
func (m *Mapper) mapTicks(e *Epoch, rawTicks int64) (clock.MediaTick, error) {
	rel, err := e.Scale.Convert(rawTicks)
	if err != nil {
		return 0, err
	}
	return clock.Add(e.BaseUnified, rel)
}

// MapRTCP maps an RTCP sender-report RTP timestamp for ssrc onto the unified
// timeline using that source's latest epoch. A missing mapping is a
// structured failure carrying the offset and stage.
func (m *Mapper) MapRTCP(ssrc uint32, rtpTS uint32, offset int64) (clock.MediaTick, error) {
	e, ok := m.bySSRC[ssrc]
	if !ok {
		return 0, model.NewOffsetError(model.StageRTCP, offset, ErrUnknownSSRC.Error(), ErrUnknownSSRC)
	}
	// Modular signed distance from the epoch start. A positive value works
	// across ordinary wraparound (e.g. start 0xFFFFFFF0, report 8 -> 24).
	// A negative value means the report is more than half a clock modulus
	// before the epoch start, so it cannot be placed inside this epoch:
	// report a structured mapping failure instead of guessing.
	rel := int64(int32(rtpTS - e.StartRawTS))
	if rel < 0 {
		return 0, model.NewOffsetError(model.StageRTCP, offset,
			"RTCP timestamp cannot be mapped inside its epoch", nil)
	}
	return m.mapTicks(e, rel)
}

// Current returns the active epoch (nil before Begin).
func (m *Mapper) Current() *Epoch { return m.current }

// Tip returns the highest unified tick assigned so far.
func (m *Mapper) Tip() clock.MediaTick { return m.tip }
