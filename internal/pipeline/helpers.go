package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"mediapipeline/internal/clock"
	"mediapipeline/internal/fixture"
	"mediapipeline/internal/merge"
	"mediapipeline/internal/rendition"
)

// buildLayers projects fixture streams onto rendition layer inputs.
func buildLayers(spec *fixture.Spec) []rendition.Layer {
	layers := make([]rendition.Layer, 0, len(spec.Streams))
	for _, st := range spec.Streams {
		layers = append(layers, rendition.Layer{
			Name:      st.Name,
			Main:      st.Main,
			Redundant: st.Redundant,
			BaseLatMS: 120,
		})
	}
	return layers
}

// toView maps a recovered layer onto the shared-clock view used by fan-in.
// Packets already carry presentation timestamps in the layer clock rate.
func toView(name string, spec *fixture.Spec, r *rendition.Result) merge.LayerView {
	var rate uint32
	for _, st := range spec.Streams {
		if st.Name == name {
			rate = st.ClockRate
		}
	}
	v := merge.LayerView{Name: name, ClockRate: rate, Packets: r.Packets}
	if len(r.Packets) > 0 && rate > 0 {
		v.StartNS = clock.RTPToNS(uint64(r.Packets[0].Timestamp), rate)
		v.EndNS = clock.RTPToNS(uint64(r.Packets[len(r.Packets)-1].Timestamp), rate)
	}
	return v
}

// avSync measures the largest presentation-time difference between the first
// two aligned layers (video rendition vs. the audio timeline it must match).
func avSync(views []merge.LayerView) float64 {
	if len(views) < 2 {
		return 0
	}
	a, b := views[0], views[1]
	n := len(a.Packets)
	if len(b.Packets) < n {
		n = len(b.Packets)
	}
	var worst clock.NS
	for i := 0; i < n; i++ {
		ta := clock.RTPToNS(uint64(a.Packets[i].Timestamp), a.ClockRate)
		tb := clock.RTPToNS(uint64(b.Packets[i].Timestamp), b.ClockRate)
		if d := clock.Abs(ta - tb); d > worst {
			worst = d
		}
	}
	return float64(worst) / 1e6
}

// bitrateFor maps a layer name to its nominal output bitrate.
func bitrateFor(name string) int {
	if name == "high" {
		return 4000
	}
	return 1500
}

// digestResults hashes the canonical JSON of the run with the top-level
// digest blanked, so identical seeds produce identical digests.
func digestResults(out *RunResult) (string, error) {
	cp := *out
	cp.Digest = ""
	b, err := json.Marshal(canonical(cp))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func canonical(v interface{}) interface{} {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out interface{}
	if err := json.Unmarshal(b, &out); err != nil {
		return v
	}
	return out
}
