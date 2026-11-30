package manifest

import (
	"fmt"

	"medialab/internal/clock"
)

// Adapter reads one schema version and writes another without losing
// information that the target schema can still express.
type Adapter struct {
	From Version
	To   Version
}

// NewAdapter validates the requested conversion.
func NewAdapter(from, to Version) (Adapter, error) {
	switch {
	case from == V1 && to == V2:
		return Adapter{From: from, To: to}, nil
	case from == to:
		return Adapter{From: from, To: to}, nil
	default:
		return Adapter{}, clock.Wrap(0, 0, clock.StageManifest, "adapter",
			fmt.Errorf("%w: cannot convert %s to %s", ErrUnsupportedVersion, from, to))
	}
}

// Convert rewrites m to the adapter's target version.
func (a Adapter) Convert(m *Manifest) (*Manifest, error) {
	if m.Version != a.From {
		return nil, clock.Wrap(0, 0, clock.StageManifest, "convert",
			fmt.Errorf("manifest is %s, adapter expects %s", m.Version, a.From))
	}
	out := Clone(m)
	out.Version = a.To
	if a.To == V2 && out.QualityFloor < 0 {
		return nil, clock.Wrap(0, 0, clock.StageManifest, "convert",
			fmt.Errorf("quality floor %v is negative", out.QualityFloor))
	}
	if a.To == V2 && out.MaxBitrate < 0 {
		return nil, clock.Wrap(0, 0, clock.StageManifest, "convert",
			fmt.Errorf("max bitrate %d is negative", out.MaxBitrate))
	}
	return out, nil
}

// AdaptV1ToV2 is the common read-v1/write-v2 path.
func AdaptV1ToV2(m *Manifest) (*Manifest, error) {
	a, err := NewAdapter(V1, V2)
	if err != nil {
		return nil, err
	}
	return a.Convert(m)
}

// Clone deep-copies a manifest so migrations never mutate their input.
func Clone(m *Manifest) *Manifest {
	out := *m
	out.Files = make([]MediaFile, len(m.Files))
	for i, f := range m.Files {
		nf := f
		nf.Tracks = make([]Track, len(f.Tracks))
		for j, t := range f.Tracks {
			nt := t
			nt.Keyframes = append([]int(nil), t.Keyframes...)
			nt.EditList = append([]Edit(nil), t.EditList...)
			nt.Segments = append([]Segment(nil), t.Segments...)
			if t.Color != nil {
				c := *t.Color
				nt.Color = &c
			}
			nf.Tracks[j] = nt
		}
		out.Files[i] = nf
	}
	return &out
}
