// Package cfg derives a justified conversion profile from measurable inputs:
// audio channel layout and sample rate, video color metadata, a target
// quality threshold and a processing budget. Every recommendation names the
// rule that triggered it, and constraints that cannot be met are listed
// explicitly rather than silently dropped.
package cfg

import (
	"fmt"
	"sort"

	"regress/internal"
)

// VideoParams describes the source video rendition.
type VideoParams struct {
	Width        int
	Height       int
	Color        string // e.g. "nclx"
	Primaries    uint16
	Transfer     uint16
	Matrix       uint16
	FullRange    bool
	QualityScore int    // measured 0..100
	TargetBPS    int64  // desired encoded bitrate
	OutputColor  string // requested output color space, "" keeps source
}

// AudioParams describes the source audio track.
type AudioParams struct {
	SampleRate int
	Channels   int
	Layout     string // "mono", "stereo", "5.1", ...
	OutputRate int    // requested sample rate, 0 keeps source
	OutputLayout string // requested channel layout, "" keeps source
}

// Budget caps processing.
type Budget struct {
	MaxBitrateBPS   int64 // ceiling for the derived output bitrate
	MaxCPUCores     int   // cores the encode may use
	MaxResampleHz   int   // ceiling on output sample rate
	MaxChannels     int   // ceiling on output channel count
	QualityFloor    int   // minimum acceptable quality score (0..100)
}

// Rule is one named decision with its quantitative trigger.
type Rule struct {
	ID      string
	Trigger string
	Action  string
	DeltaBPS int64 // effect on estimated bitrate, for transparency
}

// Profile is the derived conversion configuration.
type Profile struct {
	Resample        *Resample
	ChannelMap      *ChannelMap
	Color           ColorDecision
	EstimatedBPS    int64
	Budget          Budget
	Rules           []Rule
	Unsatisfied     []core.Finding
}

// Resample describes an audio sample-rate conversion.
type Resample struct {
	SourceHz int
	TargetHz int
	Ratio    float64
}

// ChannelMap describes an audio channel layout conversion.
type ChannelMap struct {
	SourceLayout string
	TargetLayout string
	SourceCh     int
	TargetCh     int
	Matrix       [][]float64
}

// ColorDecision describes whether color metadata is preserved or converted.
type ColorDecision struct {
	Preserve  bool
	Source    string
	Target    string
	Matrix    string
}

// DefaultBudget is the budget the demos use.
func DefaultBudget() Budget {
	return Budget{
		MaxBitrateBPS: 8_000_000,
		MaxCPUCores:   4,
		MaxResampleHz: 48000,
		MaxChannels:   2,
		QualityFloor:  70,
	}
}

// Derive builds a profile from the inputs, reporting each rule it applies and
// every constraint it cannot satisfy.
func Derive(v VideoParams, a AudioParams, b Budget) (Profile, error) {
	p := Profile{Budget: b, EstimatedBPS: v.TargetBPS}
	if v.Width <= 0 || v.Height <= 0 {
		return p, core.NewError(core.CodeParamInvalid, core.PhaseConfig,
			"video size %dx%d is not positive", v.Width, v.Height)
	}
	if v.QualityScore < 0 || v.QualityScore > 100 {
		return p, core.NewError(core.CodeParamInvalid, core.PhaseConfig,
			"quality score %d is outside 0..100", v.QualityScore)
	}
	if v.TargetBPS <= 0 {
		return p, core.NewError(core.CodeParamInvalid, core.PhaseConfig,
			"target bitrate %d is not positive", v.TargetBPS)
	}
	if b.QualityFloor < 0 || b.QualityFloor > 100 {
		return p, core.NewError(core.CodeParamInvalid, core.PhaseConfig,
			"quality floor %d is outside 0..100", b.QualityFloor)
	}

	// Audio sample rate.
	if a.SampleRate <= 0 {
		return p, core.NewError(core.CodeParamInvalid, core.PhaseConfig,
			"audio sample rate %d is not positive", a.SampleRate)
	}
	targetRate := a.SampleRate
	if a.OutputRate > 0 {
		targetRate = a.OutputRate
	}
	if b.MaxResampleHz > 0 && targetRate > b.MaxResampleHz {
		requested := targetRate
		targetRate = b.MaxResampleHz
		p.Unsatisfied = append(p.Unsatisfied, core.NewFinding(
			core.CodeConstraintUnsatisfied, core.PhaseConfig, core.SeverityWarn,
			"requested %d Hz exceeds the %d Hz budget ceiling; using %d Hz",
			requested, b.MaxResampleHz, targetRate))
	}
	if targetRate != a.SampleRate {
		p.Resample = &Resample{
			SourceHz: a.SampleRate,
			TargetHz: targetRate,
			Ratio:    float64(targetRate) / float64(a.SampleRate),
		}
		p.Rules = append(p.Rules, Rule{
			ID:      "audio.resample",
			Trigger: fmt.Sprintf("source %d Hz, target %d Hz", a.SampleRate, targetRate),
			Action:  fmt.Sprintf("resample to %d Hz", targetRate),
		})
	}

	// Audio channel layout.
	srcLayout := a.Layout
	if srcLayout == "" {
		srcLayout = layoutName(a.Channels)
	}
	targetLayout := srcLayout
	if a.OutputLayout != "" {
		targetLayout = a.OutputLayout
	}
	targetCh := layoutChannels(targetLayout)
	if targetCh == 0 {
		return p, core.NewError(core.CodeParamInvalid, core.PhaseConfig,
			"unknown channel layout %q", targetLayout)
	}
	if b.MaxChannels > 0 && targetCh > b.MaxChannels {
		p.Unsatisfied = append(p.Unsatisfied, core.NewFinding(
			core.CodeConstraintUnsatisfied, core.PhaseConfig, core.SeverityWarn,
			"requested %s exceeds the %d-channel budget ceiling", targetLayout, b.MaxChannels))
		targetLayout = "stereo"
		targetCh = 2
	}
	if targetLayout != srcLayout {
		m, err := downmix(srcLayout, targetLayout)
		if err != nil {
			p.Unsatisfied = append(p.Unsatisfied, core.NewFinding(
				core.CodeConstraintUnsatisfied, core.PhaseConfig, core.SeverityError,
				"cannot map %s to %s: %v", srcLayout, targetLayout, err))
		} else {
			p.ChannelMap = &ChannelMap{
				SourceLayout: srcLayout, TargetLayout: targetLayout,
				SourceCh: layoutChannels(srcLayout), TargetCh: targetCh,
				Matrix: m,
			}
			p.Rules = append(p.Rules, Rule{
				ID:      "audio.channelmap",
				Trigger: fmt.Sprintf("source %s, target %s", srcLayout, targetLayout),
				Action:  "apply channel downmix",
			})
		}
	}

	// Video color metadata: preserve when the source is consistent and no
	// conversion is requested, otherwise convert explicitly.
	if v.OutputColor == "" || v.OutputColor == v.Color {
		p.Color = ColorDecision{Preserve: true, Source: v.Color, Target: v.Color, Matrix: fmt.Sprintf("%d", v.Matrix)}
		p.Rules = append(p.Rules, Rule{
			ID:      "video.color.preserve",
			Trigger: fmt.Sprintf("color %s primaries=%d transfer=%d matrix=%d", v.Color, v.Primaries, v.Transfer, v.Matrix),
			Action:  "preserve color metadata",
		})
	} else {
		p.Color = ColorDecision{Preserve: false, Source: v.Color, Target: v.OutputColor}
		p.Unsatisfied = append(p.Unsatisfied, core.NewFinding(
			core.CodeConstraintUnsatisfied, core.PhaseConfig, core.SeverityWarn,
			"color conversion %s -> %s requires an explicit transform stage", v.Color, v.OutputColor))
		p.Rules = append(p.Rules, Rule{
			ID:      "video.color.convert",
			Trigger: fmt.Sprintf("source %s, requested %s", v.Color, v.OutputColor),
			Action:  "convert color metadata explicitly",
		})
	}

	// Quality and bitrate budget.
	if v.QualityScore < b.QualityFloor {
		p.Unsatisfied = append(p.Unsatisfied, core.NewFinding(
			core.CodeConstraintUnsatisfied, core.PhaseConfig, core.SeverityError,
			"quality %d is below the floor %d", v.QualityScore, b.QualityFloor))
	}
	bps := p.EstimatedBPS
	if b.MaxBitrateBPS > 0 && bps > b.MaxBitrateBPS {
		p.Rules = append(p.Rules, Rule{
			ID:       "video.bitrate.clamp",
			Trigger:  fmt.Sprintf("target %d bps exceeds budget %d bps", bps, b.MaxBitrateBPS),
			Action:   "clamp to budget",
			DeltaBPS: b.MaxBitrateBPS - bps,
		})
		p.Unsatisfied = append(p.Unsatisfied, core.NewFinding(
			core.CodeConstraintUnsatisfied, core.PhaseConfig, core.SeverityWarn,
			"target bitrate %d bps exceeds the %d bps budget; quality may drop", bps, b.MaxBitrateBPS))
		bps = b.MaxBitrateBPS
	}
	if p.Resample != nil {
		// Resampling to a lower rate saves bandwidth proportional to the
		// rate ratio.
		shrink := 1 - float64(p.Resample.TargetHz)/float64(a.SampleRate)
		saved := int64(float64(bps) * shrink / 20)
		if saved > 0 {
			p.Rules = append(p.Rules, Rule{
				ID:       "audio.bitrate.resample-savings",
				Trigger:  fmt.Sprintf("resample ratio %.3f", p.Resample.Ratio),
				Action:   "reduce audio bitrate",
				DeltaBPS: -saved,
			})
			bps -= saved
		}
	}
	p.EstimatedBPS = bps
	core.SortFindings(p.Unsatisfied)
	sort.SliceStable(p.Rules, func(i, j int) bool { return p.Rules[i].ID < p.Rules[j].ID })
	return p, nil
}

func layoutName(ch int) string {
	switch ch {
	case 1:
		return "mono"
	case 2:
		return "stereo"
	case 6:
		return "5.1"
	case 8:
		return "7.1"
	default:
		return fmt.Sprintf("%dch", ch)
	}
}

func layoutChannels(layout string) int {
	switch layout {
	case "mono":
		return 1
	case "stereo":
		return 2
	case "5.1":
		return 6
	case "7.1":
		return 8
	default:
		return 0
	}
}

// downmix returns a matrix mapping the source channel layout onto the target.
// The coefficients follow standard ITU-R BS.775 downmix weights.
func downmix(src, dst string) ([][]float64, error) {
	switch {
	case src == dst:
		identity := layoutChannels(src)
		m := make([][]float64, identity)
		for i := range m {
			m[i] = make([]float64, identity)
			m[i][i] = 1
		}
		return m, nil
	case src == "stereo" && dst == "mono":
		return [][]float64{{0.5, 0.5}}, nil
	case src == "5.1" && dst == "stereo":
		// L=FL+0.707C+0.707LS, R=FR+0.707C+0.707RS, LFE dropped.
		return [][]float64{
			{1, 0, 0.707, 0, 0.707, 0},
			{0, 1, 0.707, 0, 0, 0.707},
		}, nil
	case src == "5.1" && dst == "mono":
		return [][]float64{{0.333, 0.333, 0.333, 0, 0.25, 0.25}}, nil
	case src == "7.1" && dst == "5.1":
		return [][]float64{
			{1, 0, 0, 0, 0, 0, 0.707, 0},
			{0, 1, 0, 0, 0, 0, 0, 0.707},
			{0, 0, 1, 0, 0, 0, 0, 0},
			{0, 0, 0, 1, 0, 0, 0, 0},
			{0, 0, 0, 0, 1, 0, 0, 0},
			{0, 0, 0, 0, 0, 1, 0, 0},
		}, nil
	default:
		return nil, fmt.Errorf("no defined downmix from %s to %s", src, dst)
	}
}
