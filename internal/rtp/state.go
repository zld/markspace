package rtp

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
)

// stateDTO is the serialized form of a Reorderer. It is versioned so an
// incompatible checkpoint is rejected rather than misread.
type stateDTO struct {
	Version       int        `json:"v"`
	Window        int        `json:"window"`
	Next          uint16     `json:"next"`
	Started       bool       `json:"started"`
	NextUnwrapped int64      `json:"next_unwrapped"`
	MaxSeen       int64      `json:"max_seen"`
	HaveMax       bool       `json:"have_max"`
	LostRanges    []rangeDTO `json:"lost_ranges"`
	Stats         Stats      `json:"stats"`
	Held          []heldDTO  `json:"held"`
}

type rangeDTO struct {
	Lo     int64  `json:"lo"`
	Hi     int64  `json:"hi"`
	Forget uint64 `json:"forget"`
}

type heldDTO struct {
	Seq        uint16 `json:"seq"`
	Ordinal    uint64 `json:"ordinal"`
	Offset     int64  `json:"offset"`
	Marker     bool   `json:"marker"`
	PayloadB64 string `json:"payload"`
}

// Snapshot serializes the reorderer's complete state, including packets held
// inside the wait window, so a resumed run can continue without reading the
// packets that preceded it.
func (r *Reorderer) Snapshot() ([]byte, error) {
	d := stateDTO{
		Version: 1, Window: r.window, Next: r.next, Started: r.started,
		NextUnwrapped: r.nextUnwrapped, MaxSeen: r.maxSeen, HaveMax: r.haveMax,
		Stats: r.stats,
	}
	for _, lr := range r.lostRanges {
		d.LostRanges = append(d.LostRanges, rangeDTO{Lo: lr.lo, Hi: lr.hi, Forget: lr.forget})
	}
	for _, p := range r.held {
		d.Held = append(d.Held, heldDTO{
			Seq: p.Seq, Ordinal: p.Ordinal, Offset: p.Offset, Marker: p.Marker,
			PayloadB64: base64.StdEncoding.EncodeToString(p.Payload),
		})
	}
	return json.Marshal(d)
}

// Restore replaces the reorderer state with a previously taken snapshot.
func (r *Reorderer) Restore(b []byte) error {
	var d stateDTO
	if err := json.Unmarshal(b, &d); err != nil {
		return fmt.Errorf("rtp: restore: %w", err)
	}
	if d.Version != 1 {
		return fmt.Errorf("rtp: unsupported snapshot version %d", d.Version)
	}
	r.window = d.Window
	r.next = d.Next
	r.started = d.Started
	r.nextUnwrapped = d.NextUnwrapped
	r.maxSeen = d.MaxSeen
	r.haveMax = d.HaveMax
	r.stats = d.Stats
	r.held = make(map[uint16]*Packet, len(d.Held))
	for _, h := range d.Held {
		payload, err := base64.StdEncoding.DecodeString(h.PayloadB64)
		if err != nil {
			return fmt.Errorf("rtp: restore payload: %w", err)
		}
		r.held[h.Seq] = &Packet{
			Seq: h.Seq, Ordinal: h.Ordinal, Offset: h.Offset,
			Payload: payload, Marker: h.Marker,
		}
	}
	r.lostRanges = r.lostRanges[:0]
	for _, lr := range d.LostRanges {
		r.lostRanges = append(r.lostRanges, seqRange{lo: lr.Lo, hi: lr.Hi, forget: lr.Forget})
	}
	r.pending = nil
	r.events = nil
	r.clampWindow()
	return nil
}
