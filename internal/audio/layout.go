// Package audio normalizes channel layouts and sample rates across audio
// tracks and reports per-track statistics. A track whose channel mapping
// is unsupported fails individually without affecting other tracks.
package audio

import (
	"fmt"

	"mediapack/internal/ingest"
	"mediapack/internal/model"
)

// TargetRate is the normalized output sample rate.
const TargetRate = 48000

// TargetLayout is the normalized output channel layout.
const TargetLayout = "stereo"

// layouts maps supported input layouts to channel counts.
var layouts = map[string]int{
	"mono":   1,
	"stereo": 2,
	"5.1":    6,
}

// Track status values.
const (
	StatusOK     = "ok"
	StatusFailed = "failed"
)

// TrackStat reports the normalization of one audio track.
type TrackStat struct {
	File        string `json:"file"`
	TrackID     uint32 `json:"trackID"`
	LayoutIn    string `json:"layoutIn"`
	ChannelsIn  int    `json:"channelsIn"`
	RateIn      uint32 `json:"rateIn"`
	LayoutOut   string `json:"layoutOut,omitempty"`
	ChannelsOut int    `json:"channelsOut,omitempty"`
	RateOut     uint32 `json:"rateOut,omitempty"`
	Status      string `json:"status"`
	Error       string `json:"error,omitempty"`
}

// Report is the audio normalization result for all tracks.
type Report struct {
	TargetRate   uint32      `json:"targetRate"`
	TargetLayout string      `json:"targetLayout"`
	Tracks       []TrackStat `json:"tracks"`
}

// Normalize maps every audio track to the target rate and layout. Unknown
// layouts fail per-track; remaining tracks continue.
func Normalize(tracks []*ingest.TrackMeta) *Report {
	r := &Report{TargetRate: TargetRate, TargetLayout: TargetLayout}
	for _, t := range tracks {
		if t.Kind != ingest.KindAudio {
			continue
		}
		st := TrackStat{File: t.File, TrackID: t.TrackID}
		if t.Layout != nil {
			st.LayoutIn = t.Layout.Value
		}
		if t.SampleRate != nil {
			st.RateIn = t.SampleRate.Value
		}
		ch, ok := layouts[st.LayoutIn]
		if !ok {
			st.Status = StatusFailed
			st.Error = model.New(model.CodeUnsupported, "audio:layout", -1,
				"channel mapping %q not supported", st.LayoutIn).Error()
			r.Tracks = append(r.Tracks, st)
			continue
		}
		st.ChannelsIn = ch
		st.LayoutOut = TargetLayout
		st.ChannelsOut = layouts[TargetLayout]
		st.RateOut = TargetRate
		st.Status = StatusOK
		r.Tracks = append(r.Tracks, st)
	}
	return r
}

// Summary renders a one-line-per-track report for the terminal.
func (r *Report) Summary() []string {
	out := make([]string, 0, len(r.Tracks))
	for _, t := range r.Tracks {
		if t.Status == StatusOK {
			out = append(out, fmt.Sprintf("audio track %d: %s/%dHz -> %s/%dHz ok",
				t.TrackID, t.LayoutIn, t.RateIn, t.LayoutOut, t.RateOut))
		} else {
			out = append(out, fmt.Sprintf("audio track %d: %s failed (%s)",
				t.TrackID, t.LayoutIn, t.Error))
		}
	}
	return out
}
