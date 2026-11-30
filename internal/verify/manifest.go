// Package verify checks repaired timelines against the manifest:
// cross-representation boundary alignment and manifest-vs-segment
// duration agreement.
package verify

import (
	"fmt"
	"math/big"

	"mediarepair/internal/manifest"
	"mediarepair/internal/model"
	"mediarepair/internal/timeline"
)

// Counts summarizes a verification run.
type Counts struct {
	Segments int `json:"segments"`
	Tracks   int `json:"tracks"`
	Jumps    int `json:"jumps"`
	Repairs  int `json:"repairs"`
	Errors   int `json:"errors"`
}

// Check is one named verification result.
type Check struct {
	Name   string `json:"name"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail"`
}

// Report is the validate-stage output.
type Report struct {
	Checks       []Check       `json:"checks"`
	Counts       Counts        `json:"counts"`
	DurationDiff model.Instant `json:"duration_diff"` // manifest vs segment total, input ticks
}

// Failed reports whether any check failed.
func (r *Report) Failed() bool {
	for _, c := range r.Checks {
		if !c.Pass {
			return true
		}
	}
	return false
}

// Verify runs all checks. tracks are the repaired per-segment tracks in
// manifest order; declared durations come from the manifest.
func Verify(pl *manifest.Playlist, tracks []timeline.RepairedTrack, trep *timeline.Report) (*Report, error) {
	rep := &Report{}
	rep.Counts.Segments = len(pl.Segments)
	rep.Counts.Jumps = trep.Jumps
	rep.Counts.Repairs = len(trep.Repairs)
	rep.Counts.Errors = len(trep.Unverifiable)

	// Group repaired tracks by representation, preserving order.
	byRep := map[string][]timeline.RepairedTrack{}
	var reps []string
	for _, t := range tracks {
		if _, ok := byRep[t.TrackID]; !ok {
			reps = append(reps, t.TrackID)
		}
		byRep[t.TrackID] = append(byRep[t.TrackID], t)
	}
	rep.Counts.Tracks = len(reps)

	// Check 1: cross-representation boundary alignment. For each segment
	// index, start times of all representations must agree within one
	// tick of the input timebase.
	boundaryOK, boundaryDetail := true, "aligned"
	if len(reps) > 1 {
		first := byRep[reps[0]]
		for _, other := range reps[1:] {
			otr := byRep[other]
			n := min(len(first), len(otr))
			for i := 0; i < n; i++ {
				if len(first[i].Samples) == 0 || len(otr[i].Samples) == 0 {
					continue
				}
				a, err := first[i].Samples[0].DTS.Seconds()
				if err != nil {
					return nil, err
				}
				b, err := otr[i].Samples[0].DTS.Seconds()
				if err != nil {
					return nil, err
				}
				tick, err := oneTick(first[i].Base)
				if err != nil {
					return nil, err
				}
				diff := new(big.Rat).Sub(a, b)
				if diff.Sign() < 0 {
					diff.Neg(diff)
				}
				if diff.Cmp(tick) > 0 {
					boundaryOK = false
					boundaryDetail = fmt.Sprintf("segment %d: %s vs %s differ by %ss", i, reps[0], other, diff.RatString())
				}
			}
		}
	}
	rep.Checks = append(rep.Checks, Check{Name: "cross_representation_boundary", Pass: boundaryOK, Detail: boundaryDetail})

	// Check 2: manifest duration vs repaired segment duration, per
	// representation, within one input tick.
	durOK, durDetail := true, "matched"
	var maxDiffRat *big.Rat
	var maxDiffBase model.Timebase
	for _, r := range reps {
		declared, err := sumDeclared(pl, r)
		if err != nil {
			return nil, err
		}
		span, err := repairedSpan(byRep[r])
		if err != nil {
			return nil, err
		}
		if declared == nil || span == nil {
			continue
		}
		diff := new(big.Rat).Sub(declared, span)
		if diff.Sign() < 0 {
			diff.Neg(diff)
		}
		base := byRep[r][0].Base
		tick, err := oneTick(base)
		if err != nil {
			return nil, err
		}
		if maxDiffRat == nil || diff.Cmp(maxDiffRat) > 0 {
			maxDiffRat = new(big.Rat).Set(diff)
			maxDiffBase = base
		}
		if diff.Cmp(tick) > 0 {
			durOK = false
			durDetail = fmt.Sprintf("representation %s: manifest %ss vs segments %ss", r, declared.RatString(), span.RatString())
		}
	}
	if maxDiffRat != nil {
		if d, err := model.FromSeconds(maxDiffRat, maxDiffBase); err == nil {
			rep.DurationDiff = d
		}
	}
	rep.Checks = append(rep.Checks, Check{Name: "manifest_duration", Pass: durOK, Detail: durDetail})
	return rep, nil
}

func oneTick(base model.Timebase) (*big.Rat, error) {
	if err := base.Validate(); err != nil {
		return nil, err
	}
	return new(big.Rat).SetFrac64(base.Num, base.Den), nil
}

// sumDeclared sums manifest-declared durations of one representation.
func sumDeclared(pl *manifest.Playlist, rep string) (*big.Rat, error) {
	sum := new(big.Rat)
	found := false
	for _, s := range pl.Segments {
		track := s.Track
		if track == "" {
			track = "main"
		}
		if track != rep || s.Duration.Base.Den == 0 {
			continue
		}
		d, err := s.Duration.Seconds()
		if err != nil {
			return nil, err
		}
		sum.Add(sum, d)
		found = true
	}
	if !found {
		return nil, nil
	}
	return sum, nil
}

// repairedSpan returns end-start of one representation's repaired tracks.
func repairedSpan(tracks []timeline.RepairedTrack) (*big.Rat, error) {
	var start, end *big.Rat
	for _, t := range tracks {
		if len(t.Samples) == 0 {
			continue
		}
		first, err := t.Samples[0].DTS.Seconds()
		if err != nil {
			return nil, err
		}
		last, err := t.Samples[len(t.Samples)-1].DTS.Seconds()
		if err != nil {
			return nil, err
		}
		// extend by the last sample's duration
		n := len(t.Samples)
		var dur *big.Rat
		if n >= 2 {
			prev, err := t.Samples[n-2].DTS.Seconds()
			if err != nil {
				return nil, err
			}
			dur = new(big.Rat).Sub(last, prev)
		} else {
			dur = new(big.Rat)
		}
		endT := new(big.Rat).Add(last, dur)
		if start == nil || first.Cmp(start) < 0 {
			start = first
		}
		if end == nil || endT.Cmp(end) > 0 {
			end = endT
		}
	}
	if start == nil {
		return nil, nil
	}
	return new(big.Rat).Sub(end, start), nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
