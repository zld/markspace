package fixture

import (
	"encoding/json"
	"fmt"

	"regress/internal/manifest"
)

// manifestJSON renders the manifest that matches spec. Boundaries are derived
// from the same fragment timing used to build the media so the good case is
// consistent by construction.
func manifestJSON(spec MediaSpec) []byte {
	m := manifest.Manifest{Version: manifest.Version}
	for _, t := range spec.Tracks {
		mt := manifest.Track{
			ID:           trackName(t),
			MediaTrackID: t.ID,
			Timescale:    int64(t.Timescale),
		}
		switch t.Kind {
		case fmp4KindVideo:
			mt.Kind = manifest.KindVideo
			mt.Width, mt.Height = t.Width, t.Height
			if t.Color != nil {
				mt.Color = &manifest.Color{
					Scheme:    t.Color.Type,
					Primaries: t.Color.Primaries,
					Transfer:  t.Color.Transfer,
					Matrix:    t.Color.Matrix,
					FullRange: t.Color.FullRange,
				}
			}
		case fmp4KindAudio:
			mt.Kind = manifest.KindAudio
			mt.SampleRate = int64(t.SampleRate)
			mt.Channels = int(t.ChannelCount)
			mt.Layout = layoutFor(int(t.ChannelCount))
		}
		m.Tracks = append(m.Tracks, mt)
	}
	for _, t := range spec.Tracks {
		if t.Kind != fmp4KindVideo {
			continue
		}
		rep := manifest.Representation{
			ID:   fmt.Sprintf("%s-%dp", trackName(t), t.Height),
			Track: trackName(t),
		}
		// Nominal bandwidth scales with resolution at 1.5 bit/pixel.
		rep.BandwidthBPS = int64(t.Width) * int64(t.Height) * 3 / 2
		for f := 0; f < spec.Fragments; f++ {
			rep.Segments = append(rep.Segments, manifest.Segment{
				Index:         f,
				StartTicks:    int64(f) * int64(t.FragmentTicks()),
				DurationTicks: int64(t.FragmentTicks()),
				Fragment:      f,
				Keyframe:      t.KeyframeEvery > 0,
			})
		}
		m.Representations = append(m.Representations, rep)
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		panic(err)
	}
	return append(raw, '\n')
}

const (
	fmp4KindVideo = "video"
	fmp4KindAudio = "audio"
)

func trackName(t TrackSpec) string {
	if t.Kind == fmp4KindAudio {
		return "a1"
	}
	return "v" + itoa(uint64(t.ID))
}

func layoutFor(ch int) string {
	switch ch {
	case 1:
		return "mono"
	case 2:
		return "stereo"
	case 6:
		return "5.1"
	default:
		return fmt.Sprintf("%dch", ch)
	}
}

func itoa(v uint64) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

// DefaultManifest returns the manifest bytes matching DefaultMedia.
func DefaultManifest() []byte { return manifestJSON(DefaultMedia()) }

// ManifestFor returns the manifest bytes matching spec.
func ManifestFor(spec MediaSpec) []byte { return manifestJSON(spec) }
