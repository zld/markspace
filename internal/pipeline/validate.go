package pipeline

import (
	"fmt"

	"continuity/internal/clock"
	"continuity/internal/fault"
)

// ValidationError is one continuity rule violation, always tied to an
// asset and, where the cause is byte-addressable, an original offset.
type ValidationError struct {
	Asset  string `json:"asset"`
	Offset int64  `json:"offset"`
	Rule   string `json:"rule"`
	Detail string `json:"detail"`
}

// Validation summarizes the independent validate stage. It consumes the
// timeline produced during transform and applies continuity rules without
// re-reading or re-hashing any segment.
type Validation struct {
	OK              bool              `json:"ok"`
	Discontinuities int               `json:"discontinuities"`
	Overflow        bool              `json:"overflow"`
	VFRAssets       []string          `json:"vfr_assets"`
	DriftPPM        float64           `json:"drift_ppm"`
	Offset          int64             `json:"error_offset"`
	Errors          []ValidationError `json:"errors"`
}

// Validate runs the validate stage over a built timeline and the report's
// asset outcomes. It never mutates confirmed results.
func Validate(tl *clock.Timeline, assets []AssetOutcome) *Validation {
	v := &Validation{OK: true, Offset: -1}
	if tl == nil {
		v.OK = false
		v.Errors = append(v.Errors, ValidationError{
			Rule: "timeline", Detail: "no timeline produced", Offset: -1,
		})
		return v
	}
	v.Discontinuities = tl.Discontinuities
	v.Overflow = tl.Overflow
	v.DriftPPM = tl.DriftPPM

	for _, a := range assets {
		if a.VFR {
			v.VFRAssets = append(v.VFRAssets, a.Path)
		}
		if a.Timescale == 0 {
			v.add(a.Path, -1, "timescale", "segment declares no timescale")
		}
		if a.SampleCount == 0 {
			v.add(a.Path, -1, "samples", "segment declares no samples")
		}
	}
	if tl.Overflow {
		v.add("", -1, "time_overflow",
			"timestamp expansion exceeded the int64 addressable range")
	}
	for i := 1; i < len(tl.Rows); i++ {
		prev, cur := tl.Rows[i-1], tl.Rows[i]
		if cur.StartMs < prev.EndMs {
			v.add(cur.Segment, -1, "overlap",
				fmt.Sprintf("segment starts at %.3fms but prior ends at %.3fms",
					cur.StartMs, prev.EndMs))
		}
	}
	v.Offset = v.FirstErrorOffset()
	return v
}

func (v *Validation) add(asset string, offset int64, rule, detail string) {
	v.OK = false
	v.Errors = append(v.Errors, ValidationError{
		Asset: asset, Offset: offset, Rule: rule, Detail: detail,
	})
}

// FirstErrorOffset returns the smallest original offset among validation
// errors, or -1 when none of the violations is byte-addressable.
func (v *Validation) FirstErrorOffset() int64 {
	first := int64(-1)
	for _, e := range v.Errors {
		if e.Offset >= 0 && (first < 0 || e.Offset < first) {
			first = e.Offset
		}
	}
	return first
}

// AsFaults renders validation errors as fault errors so callers can treat
// parse and validate failures uniformly.
func (v *Validation) AsFaults() []error {
	out := make([]error, 0, len(v.Errors))
	for _, e := range v.Errors {
		kind := fault.KindTimeOverflow
		if e.Rule != "time_overflow" {
			kind = fault.KindManifest
		}
		out = append(out, fault.New(kind, e.Asset, e.Offset, "validate",
			fmt.Errorf("%s: %s", e.Rule, e.Detail)))
	}
	return out
}
