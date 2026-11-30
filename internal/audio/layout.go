// Package audio normalizes channel layouts and sample rates declared by
// fMP4 audio sample entries and the MPEG-H chnl box. Conflicts are never
// resolved by guessing: an unsupported layout is an error, and a benign
// disagreement is reported as an explicit normalization mapping.
package audio

import (
	"encoding/binary"

	"avcheck/internal/clock"
	"avcheck/internal/fault"
)

// Layout names a channel arrangement by its ordered speaker list.
type Layout struct {
	Name     string   `json:"name"`
	Channels []string `json:"channels"`
}

// Count returns the number of channels in the layout.
func (l Layout) Count() int { return len(l.Channels) }

// Supported layouts. The order of the channel names is the speaker order
// used by the MPEG-H channel order table.
var (
	Mono        = Layout{Name: "mono", Channels: []string{"C"}}
	Stereo      = Layout{Name: "stereo", Channels: []string{"L", "R"}}
	Layout5_1   = Layout{Name: "5.1", Channels: []string{"L", "R", "C", "LFE", "Ls", "Rs"}}
	Layout7_1   = Layout{Name: "7.1", Channels: []string{"L", "R", "C", "LFE", "Ls", "Rs", "Lb", "Rb"}}
	Layout5_1_2 = Layout{Name: "5.1.2", Channels: []string{"L", "R", "C", "LFE", "Ls", "Rs", "Tfl", "Tfr"}}
)

// byName indexes supported layouts.
func byName() map[string]Layout {
	return map[string]Layout{
		Mono.Name:        Mono,
		Stereo.Name:      Stereo,
		Layout5_1.Name:   Layout5_1,
		Layout7_1.Name:   Layout7_1,
		Layout5_1_2.Name: Layout5_1_2,
	}
}

// Lookup returns the supported layout with the given name.
func Lookup(name string) (Layout, error) {
	if l, ok := byName()[name]; ok {
		return l, nil
	}
	return Layout{}, fault.New(fault.StageNormalize, fault.ReasonUnsupportedAudio, -1,
		"unsupported channel layout %q", name)
}

// FromChannelCount returns the canonical layout for a bare channel count.
// Counts with more than one plausible arrangement (for example 8 channels
// as 7.1 or 5.1.2) are rejected until a chnl box disambiguates them.
func FromChannelCount(count int, offset int64) (Layout, error) {
	switch count {
	case 0:
		return Layout{}, fault.New(fault.StageNormalize, fault.ReasonUnsupportedAudio, offset,
			"channel count is zero")
	case 1:
		return Mono, nil
	case 2:
		return Stereo, nil
	case 6:
		return Layout5_1, nil
	default:
		return Layout{}, fault.New(fault.StageNormalize, fault.ReasonUnsupportedAudio, offset,
			"channel count %d has no unique supported layout; a chnl box is required", count)
	}
}

// Chnl is the decoded MPEG-H chnl box.
type Chnl struct {
	StreamStructure    uint8
	DefinedLayout      uint8
	OmittedChannelsMap uint64
	ChannelCount       uint8
	ChannelOrder       []uint8
}

// ParseChnl decodes a chnl payload including its full-box header. offset is
// the absolute byte offset of the full-box header for diagnostics.
func ParseChnl(payload []byte, offset int64) (Chnl, error) {
	if len(payload) < 5 {
		return Chnl{}, fault.New(fault.StageNormalize, fault.ReasonUnsupportedAudio, offset,
			"chnl box is %d bytes", len(payload))
	}
	c := Chnl{StreamStructure: payload[4], DefinedLayout: payload[5]}
	pos := 6
	if c.DefinedLayout == 0 {
		// Omitted-channels map, then channel count, then the order list.
		if pos+9 > len(payload) {
			return Chnl{}, fault.New(fault.StageNormalize, fault.ReasonUnsupportedAudio, offset,
				"chnl box is too short for a custom layout")
		}
		c.OmittedChannelsMap = binary.BigEndian.Uint64(payload[pos : pos+8])
		pos += 8
		c.ChannelCount = payload[pos]
		pos++
		if pos+int(c.ChannelCount) > len(payload) {
			return Chnl{}, fault.New(fault.StageNormalize, fault.ReasonUnsupportedAudio, offset,
				"chnl box declares %d channels but only %d order bytes follow",
				c.ChannelCount, len(payload)-pos)
		}
		c.ChannelOrder = append(c.ChannelOrder, payload[pos:pos+int(c.ChannelCount)]...)
	}
	return c, nil
}

// definedLayouts maps MPEG-H defined layout indices to layouts.
var definedLayouts = map[uint8]Layout{
	1: Mono,
	2: Stereo,
	3: Layout5_1,
	4: Layout7_1,
	6: Layout5_1_2,
}

// LayoutFromChnl resolves the layout described by a chnl box.
func LayoutFromChnl(c Chnl, offset int64) (Layout, error) {
	if c.DefinedLayout != 0 {
		l, ok := definedLayouts[c.DefinedLayout]
		if !ok {
			return Layout{}, fault.New(fault.StageNormalize, fault.ReasonUnsupportedAudio, offset,
				"defined channel layout %d is not supported", c.DefinedLayout)
		}
		return l, nil
	}
	if c.ChannelCount == 0 {
		return Layout{}, fault.New(fault.StageNormalize, fault.ReasonUnsupportedAudio, offset,
			"custom chnl layout has no channels")
	}
	// Custom order is only accepted when it exactly matches a supported
	// speaker sequence; no heuristic reordering is attempted.
	if c.OmittedChannelsMap != 0 {
		return Layout{}, fault.New(fault.StageNormalize, fault.ReasonUnsupportedAudio, offset,
			"custom chnl layout with omitted channels is not supported")
	}
	want := make([]string, 0, c.ChannelCount)
	order := []string{"L", "R", "C", "LFE", "Ls", "Rs", "Lb", "Rb", "Tfl", "Tfr"}
	for _, idx := range c.ChannelOrder {
		if idx == 0 || int(idx) > len(order) {
			return Layout{}, fault.New(fault.StageNormalize, fault.ReasonUnsupportedAudio, offset,
				"custom chnl channel index %d is outside the supported speaker table", idx)
		}
		want = append(want, order[idx-1])
	}
	for _, l := range byName() {
		if equalStrings(l.Channels, want) {
			return l, nil
		}
	}
	return Layout{}, fault.New(fault.StageNormalize, fault.ReasonUnsupportedAudio, offset,
		"custom chnl speaker order %v matches no supported layout", want)
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// SampleRate is a declared sample rate together with its source offset.
type SampleRate struct {
	Hz     uint32 `json:"hz"`
	Offset int64  `json:"offset"`
}

// Track declares the audio parameters observed for one track.
type Track struct {
	ChannelCount uint16
	Layout       *Layout
	Chnl         *Chnl
	Rates        []SampleRate
}

// MappedChannel is a speaker mapped from source to target layout.
type MappedChannel struct {
	Index   int    `json:"index"`
	Speaker string `json:"speaker"`
	Source  string `json:"source"`
	Action  string `json:"action"`
}

// RateMapping describes one sample-rate change.
type RateMapping struct {
	FromHz uint32      `json:"from_hz"`
	ToHz   uint32      `json:"to_hz"`
	Ratio  clock.Ratio `json:"ratio"`
	Offset int64       `json:"offset"`
}

// Normalization is the explicit conversion applied to one track.
type Normalization struct {
	SourceLayout Layout          `json:"source_layout"`
	TargetLayout Layout          `json:"target_layout"`
	Channels     []MappedChannel `json:"channels"`
	SourceRate   uint32          `json:"source_rate"`
	TargetRate   uint32          `json:"target_rate"`
	Rates        []RateMapping   `json:"rates"`
	Notes        []string        `json:"notes"`
}

// Normalize resolves the declared layout against the channel count and
// builds the mapping to the target parameters (first layout, first rate).
func Normalize(t Track) (Normalization, error) {
	var out Normalization
	if t.ChannelCount == 0 {
		return out, fault.New(fault.StageNormalize, fault.ReasonUnsupportedAudio, -1,
			"sample entry declares zero channels")
	}
	var layout Layout
	var err error
	if t.Chnl != nil {
		layout, err = LayoutFromChnl(*t.Chnl, -1)
		if err != nil {
			return out, err
		}
		if layout.Count() != int(t.ChannelCount) {
			return out, fault.New(fault.StageNormalize, fault.ReasonAudioConflict, -1,
				"chnl box describes %q with %d channels but the sample entry declares %d",
				layout.Name, layout.Count(), t.ChannelCount)
		}
	} else if t.Layout != nil {
		layout = *t.Layout
		if layout.Count() != int(t.ChannelCount) {
			return out, fault.New(fault.StageNormalize, fault.ReasonAudioConflict, -1,
				"layout %q has %d channels but the sample entry declares %d",
				layout.Name, layout.Count(), t.ChannelCount)
		}
	} else {
		layout, err = FromChannelCount(int(t.ChannelCount), -1)
		if err != nil {
			return out, err
		}
	}
	out.SourceLayout = layout
	out.TargetLayout = layout
	out.Channels = make([]MappedChannel, len(layout.Channels))
	for i, sp := range layout.Channels {
		out.Channels[i] = MappedChannel{Index: i, Speaker: sp, Source: sp, Action: "keep"}
	}
	if len(t.Rates) == 0 {
		return out, fault.New(fault.StageNormalize, fault.ReasonSampleRate, -1,
			"track declares no sample rate")
	}
	base := t.Rates[0]
	if base.Hz == 0 {
		return out, fault.New(fault.StageNormalize, fault.ReasonSampleRate, base.Offset,
			"sample rate is zero")
	}
	out.SourceRate = base.Hz
	out.TargetRate = base.Hz
	for _, r := range t.Rates[1:] {
		if r.Hz == 0 {
			return out, fault.New(fault.StageNormalize, fault.ReasonSampleRate, r.Offset,
				"sample rate is zero")
		}
		if r.Hz == base.Hz {
			continue
		}
		out.Rates = append(out.Rates, RateMapping{
			FromHz: r.Hz, ToHz: base.Hz,
			Ratio:  clock.ResampleRatio(r.Hz, base.Hz),
			Offset: r.Offset,
		})
	}
	if len(out.Rates) == 0 {
		out.Notes = []string{"sample rate consistent"}
	} else {
		out.Notes = append(out.Notes, "sample rate differs across fragments; normalized to the first declared rate")
	}
	return out, nil
}
