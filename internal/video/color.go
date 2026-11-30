// Package video normalizes color metadata carried by fMP4 sample entries
// and fragments. Colors are recorded per fragment; when fragments disagree,
// the first valid value becomes the representation baseline and every
// conflicting value is kept together with its source byte offset.
package video

import (
	"encoding/binary"

	"avcheck/internal/fault"
)

// Color is one nclx color description.
type Color struct {
	Primaries uint16 `json:"primaries"`
	Transfer  uint16 `json:"transfer"`
	Matrix    uint16 `json:"matrix"`
	FullRange bool   `json:"full_range"`
	// Offset is the byte offset of the colr box that carried this value.
	Offset int64 `json:"offset"`
}

// Valid reports whether the triple can serve as a representation baseline.
// Zero is reserved ("unknown") in every ISO/IEC 23091 field, so a zero in
// any component marks the record unusable instead of guessing a default.
func (c Color) Valid() bool {
	return c.Primaries != 0 && c.Transfer != 0 && c.Matrix != 0
}

// Conflict records a later fragment value that disagreed with the baseline.
type Conflict struct {
	Baseline    Color `json:"baseline"`
	Conflicting Color `json:"conflicting"`
}

// Resolution is the outcome of reconciling every observed fragment color.
type Resolution struct {
	Baseline  Color      `json:"baseline"`
	Conflicts []Conflict `json:"conflicts"`
	Sources   []Color    `json:"sources"`
}

// ParseColr decodes an nclx colr payload (the box payload, without the
// 8-byte box header). Non-nclx colour types cannot be compared field by
// field and are reported rather than silently ignored.
func ParseColr(payload []byte, offset int64) (Color, error) {
	if len(payload) < 4 {
		return Color{}, fault.New(fault.StageNormalize, fault.ReasonInvalidColor, offset,
			"colr box is %d bytes, shorter than its type field", len(payload))
	}
	typ := string(payload[:4])
	if typ != "nclx" {
		return Color{}, fault.New(fault.StageNormalize, fault.ReasonInvalidColor, offset,
			"unsupported colr type %q", typ)
	}
	if len(payload) < 11 {
		return Color{}, fault.New(fault.StageNormalize, fault.ReasonInvalidColor, offset,
			"nclx colr box is %d bytes, want at least 11", len(payload))
	}
	c := Color{
		Primaries: binary.BigEndian.Uint16(payload[4:6]),
		Transfer:  binary.BigEndian.Uint16(payload[6:8]),
		Matrix:    binary.BigEndian.Uint16(payload[8:10]),
		FullRange: payload[10]&0x80 != 0,
		Offset:    offset,
	}
	if !c.Valid() {
		return Color{}, fault.New(fault.StageNormalize, fault.ReasonInvalidColor, offset,
			"nclx color has a zero component: primaries=%d transfer=%d matrix=%d",
			c.Primaries, c.Transfer, c.Matrix)
	}
	return c, nil
}

// Resolve picks the baseline color and lists conflicts. Values arrive in
// media order, so the first accepted entry is the earliest fragment value.
func Resolve(values []Color) (Resolution, error) {
	var res Resolution
	res.Sources = append(res.Sources, values...)
	for _, c := range values {
		if !c.Valid() {
			return Resolution{}, fault.New(fault.StageNormalize, fault.ReasonInvalidColor, c.Offset,
				"color record is incomplete: primaries=%d transfer=%d matrix=%d",
				c.Primaries, c.Transfer, c.Matrix)
		}
		if !res.Baseline.Valid() {
			res.Baseline = c
			continue
		}
		if sameColor(res.Baseline, c) {
			continue
		}
		res.Conflicts = append(res.Conflicts, Conflict{Baseline: res.Baseline, Conflicting: c})
	}
	if !res.Baseline.Valid() {
		return Resolution{}, fault.New(fault.StageNormalize, fault.ReasonInvalidColor, -1,
			"no valid color metadata was found")
	}
	return res, nil
}

func sameColor(a, b Color) bool {
	return a.Primaries == b.Primaries && a.Transfer == b.Transfer &&
		a.Matrix == b.Matrix && a.FullRange == b.FullRange
}
