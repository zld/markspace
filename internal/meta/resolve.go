// Package meta resolves parsed track metadata into a validated view: it
// checks crop rectangles against the source dimensions and detects
// conflicting colour descriptions. Original values and their sources are
// never rewritten; conflicts are flagged, not silently overwritten.
package meta

import (
	"mediapipeline/internal/model"
)

// Report is the resolution outcome for one input set of tracks.
type Report struct {
	Tracks []*model.TrackDesc
	Errors []*model.MediaError
}

// OK reports whether every track resolved without a hard error.
func (r *Report) OK() bool { return len(r.Errors) == 0 }

// Resolve validates all tracks and attaches per-track errors. The returned
// report aggregates the same errors so callers can fail the pipeline without
// losing the track-local information.
func Resolve(tracks []*model.TrackDesc) *Report {
	r := &Report{Tracks: tracks}
	for _, tr := range tracks {
		if e := validateCrop(tr); e != nil {
			tr.AddError(e)
			r.Errors = append(r.Errors, e)
		}
		if e := resolveColor(tr); e != nil {
			tr.AddError(e)
			r.Errors = append(r.Errors, e)
		}
	}
	return r
}

// validateCrop rejects an empty crop and any rectangle that extends beyond
// the decoded source frame. The error carries the track id and the byte
// offset of the crop declaration.
func validateCrop(tr *model.TrackDesc) *model.MediaError {
	if !tr.Crop.Set {
		return nil
	}
	c := tr.Crop.Value
	switch {
	case c.Width == 0 || c.Height == 0:
		return model.NewError(model.CodeCropIllegal, tr.ID, tr.Crop.Offset,
			"crop %dx%d has zero extent", c.Width, c.Height)
	case tr.Width > 0 && uint64(c.X)+uint64(c.Width) > uint64(tr.Width):
		return model.NewError(model.CodeCropIllegal, tr.ID, tr.Crop.Offset,
			"crop x=%d width=%d exceeds source width %d", c.X, c.Width, tr.Width)
	case tr.Height > 0 && uint64(c.Y)+uint64(c.Height) > uint64(tr.Height):
		return model.NewError(model.CodeCropIllegal, tr.ID, tr.Crop.Offset,
			"crop y=%d height=%d exceeds source height %d", c.Y, c.Height, tr.Height)
	}
	return nil
}

// resolveColor keeps every declaration. When two declarations of the same
// colour tag disagree, the track is marked unresolved and a conflict error is
// raised; equal declarations are left untouched.
func resolveColor(tr *model.TrackDesc) *model.MediaError {
	if len(tr.Colors) < 2 {
		return nil
	}
	first := -1
	for i := range tr.Colors {
		if tr.Colors[i].Value.Tag != "nclx" {
			continue
		}
		if first < 0 {
			first = i
			continue
		}
		if !sameColor(tr.Colors[first].Value, tr.Colors[i].Value) {
			tr.ColorUnresolved = true
			return model.NewError(model.CodeColorConflict, tr.ID, tr.Colors[i].Offset,
				"conflicting %s declarations: %+v from %s vs %+v from %s",
				tr.Colors[i].Value.Tag,
				tr.Colors[first].Value, tr.Colors[first].Source,
				tr.Colors[i].Value, tr.Colors[i].Source)
		}
	}
	return nil
}

func sameColor(a, b model.ColorDesc) bool {
	return a.Primaries == b.Primaries &&
		a.Transfer == b.Transfer &&
		a.Matrix == b.Matrix &&
		a.FullRange == b.FullRange
}
