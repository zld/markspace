package mp4

import (
	"errors"
	"fmt"

	"github.com/abema/go-mp4"

	"medialab/internal/clock"
)

// FieldConflict records two different observed values for one field. The
// first observed value is kept as authoritative; the conflicting value is
// preserved for explanation rather than overwriting it.
type FieldConflict struct {
	Field       string
	Primary     string
	Conflicting string
	PrimaryBox  string
	OtherBox    string
	Offset      int64
}

// layoutBuilder accumulates descriptive fields with provenance.
type layoutBuilder struct {
	layout   *Layout
	primary  map[string]string
	conflict map[string]bool
}

func (b *layoutBuilder) observe(field, value, box string, offset int64) bool {
	b.layout.Sources = append(b.layout.Sources, FieldSource{
		Field: field, Value: value, Box: box, Offset: offset,
	})
	if prev, ok := b.primary[field]; ok {
		if prev != value && !b.conflict[field] {
			b.conflict[field] = true
			b.layout.Conflicts = append(b.layout.Conflicts, FieldConflict{
				Field: field, Primary: prev, Conflicting: value, Offset: offset,
			})
		}
		return false
	}
	b.primary[field] = value
	return true
}

// parseLayout fills Layout from the sample description entries, recording
// every observed source. Conflicting values are reported, never silently
// replaced by a default.
func parseLayout(entries []boxPayload, track *Track, stsd *mp4.Stsd) error {
	layout := &track.Layout
	layout.Kind = track.HandlerKind()
	b := &layoutBuilder{layout: layout, primary: map[string]string{}, conflict: map[string]bool{}}

	sawEntry := false
	for _, bp := range entries {
		offset := int64(bp.Info.Offset)
		switch p := bp.Payload.(type) {
		case *mp4.VisualSampleEntry:
			sawEntry = true
			codec := bp.Info.Type.String()
			if layout.Codec == "" {
				layout.Codec = codec
			}
			if b.observe("width", fmt.Sprintf("%d", p.Width), codec, offset) {
				layout.Width = uint32(p.Width)
			}
			if b.observe("height", fmt.Sprintf("%d", p.Height), codec, offset) {
				layout.Height = uint32(p.Height)
			}
		case *mp4.AudioSampleEntry:
			sawEntry = true
			codec := bp.Info.Type.String()
			if layout.Codec == "" {
				layout.Codec = codec
			}
			if b.observe("channel_count", fmt.Sprintf("%d", p.ChannelCount), codec, offset) {
				layout.ChannelCount = p.ChannelCount
			}
			rate := p.SampleRate >> 16
			if b.observe("sample_rate", fmt.Sprintf("%d", rate), codec, offset) {
				layout.SampleRate = rate
			}
		case *mp4.Colr:
			sawEntry = true
			colourType := string(p.ColourType[:])
			info := &ColorInfo{
				Primaries:      p.ColourPrimaries,
				Transfer:       p.TransferCharacteristics,
				Matrix:         p.MatrixCoefficients,
				FullRange:      p.FullRangeFlag,
				ColourType:     colourType,
				DescriptorPath: "colr",
				Present:        true,
			}
			if b.observe("colour_primaries", fmt.Sprintf("%d", p.ColourPrimaries), "colr", offset) {
				layout.Color = info
			}
			b.observe("transfer_characteristics", fmt.Sprintf("%d", p.TransferCharacteristics), "colr", offset)
			b.observe("matrix_coefficients", fmt.Sprintf("%d", p.MatrixCoefficients), "colr", offset)
			b.observe("full_range", fmt.Sprintf("%t", p.FullRangeFlag), "colr", offset)
		}
	}
	if !sawEntry && stsd != nil && stsd.EntryCount > 0 {
		return clock.Wrap(track.ID, int64(stsd.EntryCount), clock.StageParse, "stsd",
			errors.New("no supported sample entry in stsd"))
	}
	return nil
}
