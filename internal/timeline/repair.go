// Package timeline merges per-segment track timelines, detects backward
// jumps, over-threshold gaps and reference-clock wrap, and computes repair
// offsets. Raw values are always preserved alongside repaired ones.
package timeline

import (
	"math/big"

	"mediarepair/internal/model"
	"mediarepair/internal/segment"
)

// Repair kinds.
const (
	KindBackward = "backward"
	KindJump     = "jump"
	KindWrap     = "wrap"
)

// Options controls repair detection.
type Options struct {
	// JumpThreshold is the maximum tolerated forward gap between
	// consecutive segments, as a duration.
	JumpThreshold model.Instant
}

// Repair records one correction with original and repaired values.
type Repair struct {
	TrackID  string
	Kind     string
	Position int64         // original byte offset in the source file
	Original model.Instant // raw boundary value before repair
	Repaired model.Instant // value after repair
	Offset   model.Instant // applied offset (Repaired - Original)
}

// Report summarizes a repair run.
type Report struct {
	Repairs      []Repair
	Unverifiable []string // track sources whose boundary cannot be determined
	Jumps        int
}

// RepairedSample keeps raw and repaired timing side by side.
type RepairedSample struct {
	RawDTS, RawPTS model.Instant
	DTS, PTS       model.Instant
	Position       int64
	Index          int
}

// RepairedTrack is one segment track after repair.
type RepairedTrack struct {
	TrackID string
	Source  string
	Base    model.Timebase
	Samples []RepairedSample
}

// RepairTracks repairs an ordered sequence of segments of one
// representation. declared[i] is the manifest-declared duration of
// segs[i]. Segments whose boundary cannot be uniquely determined are
// marked unverifiable and left unmodified rather than silently
// concatenated.
func RepairTracks(segs []*segment.TrackData, declared []model.Instant, opts Options) ([]RepairedTrack, *Report, error) {
	rep := &Report{}
	out := make([]RepairedTrack, 0, len(segs))
	var prevEnd *big.Rat // repaired end of previous segment, in seconds
	for i, td := range segs {
		rt, err := convertTrack(td, rep)
		if err != nil {
			return nil, nil, err
		}
		if len(rt.Samples) == 0 {
			rep.Unverifiable = append(rep.Unverifiable, td.Source)
			out = append(out, rt)
			prevEnd = nil
			continue
		}
		if prevEnd != nil {
			first, err := rt.Samples[0].DTS.Seconds()
			if err != nil {
				return nil, nil, err
			}
			thr, err := opts.JumpThreshold.Seconds()
			if err != nil {
				return nil, nil, err
			}
			gap := new(big.Rat).Sub(first, prevEnd)
			var kind string
			switch {
			case gap.Sign() < 0:
				kind = KindBackward
			case gap.Cmp(thr) > 0:
				kind = KindJump
				rep.Jumps++
			}
			if kind != "" {
				offset := new(big.Rat).Sub(prevEnd, first)
				offInst, err := model.FromSeconds(offset, rt.Base)
				if err != nil {
					// Boundary not uniquely representable: mark and
					// leave the track untouched.
					rep.Unverifiable = append(rep.Unverifiable, td.Source)
					out = append(out, rt)
					prevEnd = nil
					continue
				}
				rep.Repairs = append(rep.Repairs, Repair{
					TrackID:  rt.TrackID,
					Kind:     kind,
					Position: rt.Samples[0].Position,
					Original: rt.Samples[0].DTS,
					Repaired: model.Instant{Ticks: rt.Samples[0].DTS.Ticks + offInst.Ticks, Base: rt.Base},
					Offset:   offInst,
				})
				shiftTrack(&rt, offInst.Ticks)
			}
		}
		end, err := trackEnd(rt, declared[i])
		if err != nil {
			return nil, nil, err
		}
		if end == nil {
			rep.Unverifiable = append(rep.Unverifiable, td.Source)
			prevEnd = nil
		} else {
			prevEnd = end
		}
		out = append(out, rt)
	}
	return out, rep, nil
}

// convertTrack copies a parsed track into repaired form, applying
// within-track clock wrap correction using the track modulus.
func convertTrack(td *segment.TrackData, rep *Report) (RepairedTrack, error) {
	rt := RepairedTrack{TrackID: td.TrackID, Source: td.Source, Base: td.Base}
	if err := td.Base.Validate(); err != nil {
		return rt, &model.Error{Stage: model.StageTransform, File: td.Source, Track: td.TrackID, Reason: "invalid timebase", Err: err}
	}
	var wrapOffset int64
	var prevRaw int64
	for i, s := range td.Samples {
		raw := s.DTS.Ticks
		if td.Modulus != 0 && i > 0 {
			half := int64(td.Modulus / 2)
			if raw-prevRaw < -half {
				wrapOffset += int64(td.Modulus)
				rep.Repairs = append(rep.Repairs, Repair{
					TrackID:  td.TrackID,
					Kind:     KindWrap,
					Position: s.Position,
					Original: model.Instant{Ticks: raw, Base: td.Base},
					Repaired: model.Instant{Ticks: raw + wrapOffset, Base: td.Base},
					Offset:   model.Instant{Ticks: wrapOffset, Base: td.Base},
				})
			} else if raw-prevRaw > half {
				wrapOffset -= int64(td.Modulus)
				rep.Repairs = append(rep.Repairs, Repair{
					TrackID:  td.TrackID,
					Kind:     KindWrap,
					Position: s.Position,
					Original: model.Instant{Ticks: raw, Base: td.Base},
					Repaired: model.Instant{Ticks: raw + wrapOffset, Base: td.Base},
					Offset:   model.Instant{Ticks: wrapOffset, Base: td.Base},
				})
			}
		}
		prevRaw = raw
		dtsDelta := s.PTS.Ticks - s.DTS.Ticks
		rt.Samples = append(rt.Samples, RepairedSample{
			RawDTS:   s.DTS,
			RawPTS:   s.PTS,
			DTS:      model.Instant{Ticks: raw + wrapOffset, Base: td.Base},
			PTS:      model.Instant{Ticks: raw + wrapOffset + dtsDelta, Base: td.Base},
			Position: s.Position,
			Index:    s.Index,
		})
	}
	return rt, nil
}

// shiftTrack applies a tick offset to all repaired samples of a track.
func shiftTrack(rt *RepairedTrack, ticks int64) {
	for i := range rt.Samples {
		rt.Samples[i].DTS.Ticks += ticks
		rt.Samples[i].PTS.Ticks += ticks
	}
}

// trackEnd returns the repaired end time (last DTS + duration) in seconds,
// or nil when it cannot be uniquely determined.
func trackEnd(rt RepairedTrack, declared model.Instant) (*big.Rat, error) {
	n := len(rt.Samples)
	if n == 0 {
		return nil, nil
	}
	last, err := rt.Samples[n-1].DTS.Seconds()
	if err != nil {
		return nil, err
	}
	var dur *big.Rat
	if n >= 2 {
		first, err := rt.Samples[0].DTS.Seconds()
		if err != nil {
			return nil, err
		}
		dur = new(big.Rat).Sub(last, first)
		dur.Quo(dur, new(big.Rat).SetInt64(int64(n-1)))
	} else if declared.Base.Den != 0 {
		d, err := declared.Seconds()
		if err != nil {
			return nil, err
		}
		dur = d
	} else {
		return nil, nil
	}
	return new(big.Rat).Add(last, dur), nil
}
