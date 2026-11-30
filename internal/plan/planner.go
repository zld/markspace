// Package plan derives a principled conversion configuration from explicit
// delivery metrics: a quality threshold, a bitrate ceiling and a processing
// budget. Every chosen parameter records the constraint it satisfies.
package plan

import (
	"errors"
	"fmt"
	"math"
	"sort"

	"medialab/internal/clock"
	"medialab/internal/manifest"
	"medialab/internal/mp4"
)

var (
	// ErrUnsatisfiable reports constraints that cannot all hold at once.
	ErrUnsatisfiable = errors.New("constraints cannot be satisfied simultaneously")
	// ErrInvalidMetrics reports out-of-range planning inputs.
	ErrInvalidMetrics = errors.New("invalid planning metrics")
)

// Metrics are the requested delivery bounds.
type Metrics struct {
	// QualityFloor is the minimum acceptable quality score in [0,1].
	QualityFloor float64
	// MaxBitrate is the ceiling for the total output bitrate in bits/s.
	// Zero means the manifest's own ceiling (or none).
	MaxBitrate int64
	// BudgetMs caps the estimated processing time in milliseconds. Zero
	// means unbounded.
	BudgetMs int64
}

// Constraint names the source of one parameter decision.
type Constraint struct {
	// Name is the parameter or rule that produced the decision.
	Name string
	// Bound is the limit applied.
	Bound string
	// Source names who supplied the bound.
	Source string
	// Detail explains the derivation.
	Detail string
}

// TrackPlan is the conversion configuration for one track.
type TrackPlan struct {
	TrackID   uint32
	Kind      string
	Codec     string
	Timescale uint32
	// OutputCodec is the selected encoder.
	OutputCodec string
	// OutputChannels and OutputSampleRate apply to audio.
	OutputChannels   uint16
	OutputSampleRate uint32
	// OutputWidth and OutputHeight apply to video.
	OutputWidth  uint32
	OutputHeight uint32
	// CRF is the constant-rate-factor-ish quality knob for the video path.
	CRF int
	// TargetBitrate is the per-track bitrate ceiling in bits/s.
	TargetBitrate int64
	// EstimatedQuality is the modelled quality at CRF.
	EstimatedQuality float64
	// EstimatedEncodeMs is the modelled processing time.
	EstimatedEncodeMs int64
	Constraints       []Constraint
	// Explanation records where each source layout value came from.
	Explanation []string
}

// Config is the whole conversion plan.
type Config struct {
	Metrics      Metrics
	Tracks       []TrackPlan
	TotalBitrate int64
	EstimateMs   int64
	Constraints  []Constraint
	// Unmet lists constraints that could not be honoured; when non-empty
	// the plan is unusable for delivery.
	Unmet []string
}

// sourceInfo bundles the manifest track and the parsed media layout.
type sourceInfo struct {
	Track  manifest.Track
	Layout *mp4.Layout
}

// Plan builds a configuration for the manifest, using parsed layouts where
// available. A nil parsed map means the manifest's metadata is the only
// source; in that case missing fields are reported, never defaulted.
func Plan(m *manifest.Manifest, parsed map[string]*mp4.File, metrics Metrics) (*Config, error) {
	if err := validateMetrics(metrics); err != nil {
		return nil, err
	}
	cfg := &Config{Metrics: metrics}
	cfg.Constraints = append(cfg.Constraints,
		Constraint{Name: "quality_floor", Bound: fmt.Sprintf("%.3f", metrics.QualityFloor), Source: "cli", Detail: "minimum modelled quality"},
		Constraint{Name: "max_bitrate", Bound: fmt.Sprintf("%d", metrics.MaxBitrate), Source: "cli", Detail: "total output bitrate ceiling"},
		Constraint{Name: "budget_ms", Bound: fmt.Sprintf("%d", metrics.BudgetMs), Source: "cli", Detail: "processing time budget"},
	)
	if metrics.MaxBitrate <= 0 && m.MaxBitrate > 0 {
		cfg.Constraints = append(cfg.Constraints, Constraint{
			Name: "max_bitrate", Bound: fmt.Sprintf("%d", m.MaxBitrate), Source: "manifest",
			Detail: "manifest ceiling used because the CLI did not set one",
		})
	}

	for _, f := range m.Files {
		var layoutByID map[uint32]*mp4.Layout
		if pf := parsed[f.Path]; pf != nil {
			layoutByID = map[uint32]*mp4.Layout{}
			for _, tr := range pf.Tracks {
				layoutByID[tr.ID] = &tr.Layout
			}
		}
		for _, t := range f.Tracks {
			src := sourceInfo{Track: t}
			if layoutByID != nil {
				src.Layout = layoutByID[t.ID]
			}
			tp, err := planTrack(src)
			if err != nil {
				return nil, err
			}
			cfg.Tracks = append(cfg.Tracks, tp)
			cfg.TotalBitrate += tp.TargetBitrate
			cfg.EstimateMs += tp.EstimatedEncodeMs
		}
	}

	// Track rationale is flattened only after refinement, so the reported
	// bounds match the decisions actually made.
	if err := fitConstraints(cfg, m); err != nil {
		cfg.Constraints = append(cfg.Constraints, collectTrackConstraints(cfg.Tracks)...)
		return cfg, err
	}
	cfg.Constraints = append(cfg.Constraints, collectTrackConstraints(cfg.Tracks)...)
	return cfg, nil
}

func validateMetrics(m Metrics) error {
	if math.IsNaN(m.QualityFloor) || m.QualityFloor < 0 || m.QualityFloor > 1 {
		return clock.Wrap(0, 0, clock.StagePlan, "metrics",
			fmt.Errorf("%w: quality floor %v outside [0,1]", ErrInvalidMetrics, m.QualityFloor))
	}
	if m.MaxBitrate < 0 {
		return clock.Wrap(0, 0, clock.StagePlan, "metrics",
			fmt.Errorf("%w: max bitrate %d is negative", ErrInvalidMetrics, m.MaxBitrate))
	}
	if m.BudgetMs < 0 {
		return clock.Wrap(0, 0, clock.StagePlan, "metrics",
			fmt.Errorf("%w: budget %d ms is negative", ErrInvalidMetrics, m.BudgetMs))
	}
	return nil
}

func planTrack(src sourceInfo) (TrackPlan, error) {
	t := src.Track
	tp := TrackPlan{
		TrackID: t.ID, Kind: t.Kind, Codec: t.Codec, Timescale: t.Timescale,
	}
	layout := effectiveLayout(t, src.Layout)
	tp.Explanation = append(tp.Explanation, layout.explain...)

	switch t.Kind {
	case "video":
		if layout.width == 0 || layout.height == 0 {
			return tp, clock.Wrap(t.ID, 0, clock.StagePlan, "video",
				fmt.Errorf("%w: video track has no width/height (missing or conflicting metadata)",
					ErrInvalidMetrics))
		}
		tp.OutputWidth, tp.OutputHeight = layout.width, layout.height
		tp.OutputCodec = chooseVideoCodec(t.Codec, layout.colorKnown)
		tp.CRF = crfForQuality(0.95) // placeholder; refined by fitConstraints
		if t.FrameRate != "" {
			tp.Explanation = append(tp.Explanation, "frame_rate="+t.FrameRate+" from "+layout.frameRateSource)
		}
	case "audio":
		if layout.channelCount == 0 || layout.sampleRate == 0 {
			return tp, clock.Wrap(t.ID, 0, clock.StagePlan, "audio",
				fmt.Errorf("%w: audio track has no channel layout or sample rate", ErrInvalidMetrics))
		}
		tp.OutputChannels = layout.channelCount
		tp.OutputSampleRate = layout.sampleRate
		tp.OutputCodec = chooseAudioCodec(t.Codec, layout.channelCount)
		if layout.channelCount > 2 {
			tp.Explanation = append(tp.Explanation,
				fmt.Sprintf("channel_count=%d preserved; downmixing is not applied by default", layout.channelCount))
		}
	default:
		tp.OutputCodec = t.Codec
		tp.Explanation = append(tp.Explanation, "track kind "+t.Kind+" is copied unchanged")
	}
	return tp, nil
}

// effectiveLayout merges the manifest's declared values with the parsed
// file's actual values. The parsed value wins when present; a disagreement
// is surfaced in the explanation, never silently dropped.
type mergedLayout struct {
	width, height   uint32
	channelCount    uint16
	sampleRate      uint32
	colorKnown      bool
	frameRateSource string
	explain         []string
}

func effectiveLayout(t manifest.Track, parsed *mp4.Layout) mergedLayout {
	var out mergedLayout
	if parsed != nil {
		out.width, out.height = parsed.Width, parsed.Height
		out.channelCount, out.sampleRate = parsed.ChannelCount, parsed.SampleRate
		out.colorKnown = parsed.Color != nil
		out.explain = append(out.explain, "layout from parsed media (track "+fmt.Sprint(t.ID)+")")
		for _, c := range parsed.Conflicts {
			out.explain = append(out.explain, fmt.Sprintf(
				"metadata conflict on %s: parsed %q wins over %q (box %s at offset %d)",
				c.Field, c.Primary, c.Conflicting, c.OtherBox, c.Offset))
		}
	}
	// Fill only genuinely missing fields from the manifest.
	if out.width == 0 && t.Width != 0 {
		out.width = t.Width
		out.explain = append(out.explain, "width from manifest (media layout missing)")
	}
	if out.height == 0 && t.Height != 0 {
		out.height = t.Height
		out.explain = append(out.explain, "height from manifest (media layout missing)")
	}
	if out.channelCount == 0 && t.ChannelCount != 0 {
		out.channelCount = t.ChannelCount
		out.explain = append(out.explain, "channel_count from manifest (media layout missing)")
	}
	if out.sampleRate == 0 && t.SampleRate != 0 {
		out.sampleRate = t.SampleRate
		out.explain = append(out.explain, "sample_rate from manifest (media layout missing)")
	}
	if out.channelCount != 0 && t.ChannelCount != 0 && out.channelCount != t.ChannelCount {
		out.explain = append(out.explain, fmt.Sprintf(
			"metadata conflict on channel_count: media %d wins over manifest %d",
			out.channelCount, t.ChannelCount))
	}
	if out.sampleRate != 0 && t.SampleRate != 0 && out.sampleRate != t.SampleRate {
		out.explain = append(out.explain, fmt.Sprintf(
			"metadata conflict on sample_rate: media %d wins over manifest %d",
			out.sampleRate, t.SampleRate))
	}
	if t.Color != nil && parsed != nil && parsed.Color == nil {
		out.colorKnown = true
		out.explain = append(out.explain, "colour metadata from manifest (no colr box in media)")
	} else if t.Color != nil {
		out.colorKnown = true
	}
	out.frameRateSource = "manifest"
	return out
}

func chooseVideoCodec(source string, _ bool) string {
	// Keep a supported source codec to avoid a needless generation loss;
	// other sources fall back to H.264. Colour metadata does not change the
	// choice: both candidates carry nclx unchanged.
	switch source {
	case "avc1", "hvc1", "hev1":
		return source
	}
	return "h264"
}

// audioShare derives an audio bitrate from the channel layout: 48 kb/s per
// discrete channel, with a 128 kb/s floor for stereo delivery.
func audioShare(tp TrackPlan) int64 {
	share := int64(tp.OutputChannels) * 48_000
	if share < 128_000 {
		share = 128_000
	}
	return share
}

func chooseAudioCodec(source string, channels uint16) string {
	// AAC cannot carry more than 8 discrete channels in the common profile;
	// above that keep the source codec rather than truncating layout.
	if channels > 8 {
		if source != "" {
			return source
		}
		return "pcm"
	}
	switch source {
	case "mp4a", "aac":
		return "aac"
	}
	return "aac"
}

// fitConstraints applies the bitrate ceiling and processing budget to the
// track plans, tightening quality until the budget holds, and reports
// explicit failures when the floor cannot be met.
func fitConstraints(cfg *Config, m *manifest.Manifest) error {
	// Determine the bitrate ceiling: CLI first, manifest second, else a
	// codec-derived default that is still reported as a source.
	ceiling := cfg.Metrics.MaxBitrate
	ceilingSource := "cli"
	if ceiling <= 0 {
		ceiling = m.MaxBitrate
		ceilingSource = "manifest"
	}
	if ceiling <= 0 {
		ceiling = 20_000_000
		ceilingSource = "default"
		cfg.Constraints = append(cfg.Constraints, Constraint{
			Name: "max_bitrate", Bound: fmt.Sprintf("%d", ceiling), Source: ceilingSource,
			Detail: "no ceiling supplied; codec default applied and reported",
		})
	}

	// Audio takes a layout-derived share of the ceiling first; the video
	// tracks split the remainder proportionally by pixel area, so the sum
	// can never exceed the ceiling.
	audioTotal := int64(0)
	for _, tp := range cfg.Tracks {
		if tp.Kind == "audio" {
			audioTotal += audioShare(tp)
		}
	}
	if audioTotal > ceiling {
		cfg.Unmet = []string{fmt.Sprintf(
			"audio bitrate %d alone exceeds ceiling %d", audioTotal, ceiling)}
		return clock.Wrap(0, 0, clock.StagePlan, "constraints",
			fmt.Errorf("%w: %s", ErrUnsatisfiable, cfg.Unmet[0]))
	}
	videoBudget := ceiling - audioTotal
	videoWeight := 0.0
	for _, tp := range cfg.Tracks {
		if tp.Kind == "video" {
			videoWeight += float64(tp.OutputWidth) * float64(tp.OutputHeight)
		}
	}
	if videoWeight == 0 {
		videoWeight = 1
	}

	// Resolve the budget and quality floor the same way as the bitrate
	// ceiling: an explicit CLI value wins, then the manifest's own bound.
	// Nothing is left silently unchecked.
	budgetMs := cfg.Metrics.BudgetMs
	budgetSource := "cli"
	if budgetMs <= 0 && m.BudgetMs > 0 {
		budgetMs = m.BudgetMs
		budgetSource = "manifest"
	}
	qualityFloor := cfg.Metrics.QualityFloor
	qualitySource := "cli"
	if qualityFloor <= 0 && m.QualityFloor > 0 {
		qualityFloor = m.QualityFloor
		qualitySource = "manifest"
	}
	if budgetMs > 0 && budgetSource == "manifest" {
		cfg.Constraints = append(cfg.Constraints, Constraint{
			Name: "budget_ms", Bound: fmt.Sprintf("%d", budgetMs), Source: budgetSource,
			Detail: "manifest budget used because the CLI did not set one",
		})
	}
	if qualitySource == "manifest" {
		cfg.Constraints = append(cfg.Constraints, Constraint{
			Name: "quality_floor", Bound: fmt.Sprintf("%.3f", qualityFloor), Source: qualitySource,
			Detail: "manifest quality floor used because the CLI did not set one",
		})
	}
	var unmet []string

	for i := range cfg.Tracks {
		tp := &cfg.Tracks[i]
		switch tp.Kind {
		case "video":
			weight := float64(tp.OutputWidth) * float64(tp.OutputHeight) / videoWeight
			share := int64(float64(videoBudget) * weight)
			tp.TargetBitrate = share
			tp.Constraints = append(tp.Constraints, Constraint{
				Name: "max_bitrate", Bound: fmt.Sprintf("%d", share), Source: ceilingSource,
				Detail: fmt.Sprintf("proportional share of %d by pixel area", videoBudget),
			})
			// Choose the highest CRF (smallest file) that still meets the
			// quality floor; the CRF curve is monotone, so the first CRF
			// satisfying the floor is the most economical.
			crf := crfMax
			for c := crfMax; c >= crfMin; c-- {
				if qualityForCRF(c) >= qualityFloor {
					crf = c
					break
				}
			}
			if qualityForCRF(crf) < qualityFloor {
				unmet = append(unmet, fmt.Sprintf(
					"quality_floor %.3f cannot be met by any supported CRF (best %.3f)",
					qualityFloor, qualityForCRF(crfMin)))
			}
			tp.CRF = crf
			tp.EstimatedQuality = qualityForCRF(crf)
			tp.Constraints = append(tp.Constraints, Constraint{
				Name: "crf", Bound: fmt.Sprint(crf), Source: "quality_floor",
				Detail: fmt.Sprintf("lowest-cost CRF meeting quality %.3f (modelled %.3f)",
					qualityFloor, tp.EstimatedQuality),
			})
			tp.EstimatedEncodeMs = estimateEncodeMs(tp.OutputWidth, tp.OutputHeight, 30, tp.CRF)
			tp.Constraints = append(tp.Constraints, Constraint{
				Name: "encode_ms", Bound: fmt.Sprint(tp.EstimatedEncodeMs), Source: "model",
				Detail: fmt.Sprintf("%dx%d at CRF %d", tp.OutputWidth, tp.OutputHeight, tp.CRF),
			})
			// A bitrate share below the codec's practical floor makes the
			// quality floor unachievable at any CRF.
			minViable := minViableBitrate(tp.OutputWidth, tp.OutputHeight, 30, qualityFloor)
			if share < minViable {
				unmet = append(unmet, fmt.Sprintf(
					"track %d: bitrate share %d below viable minimum %d for %dx%d",
					tp.TrackID, share, minViable, tp.OutputWidth, tp.OutputHeight))
			}
		case "audio":
			share := audioShare(*tp)
			tp.TargetBitrate = share
			tp.EstimatedQuality = 1
			tp.EstimatedEncodeMs = int64(tp.OutputSampleRate) / 1000
			if tp.EstimatedEncodeMs < 1 {
				tp.EstimatedEncodeMs = 1
			}
			tp.Constraints = append(tp.Constraints, Constraint{
				Name: "bitrate", Bound: fmt.Sprint(share), Source: "layout",
				Detail: fmt.Sprintf("%d channels x 48 kb/s", tp.OutputChannels),
			})
		default:
			tp.EstimatedQuality = 1
		}
	}

	// Recompute totals after refinement.
	cfg.TotalBitrate, cfg.EstimateMs = 0, 0
	for _, tp := range cfg.Tracks {
		cfg.TotalBitrate += tp.TargetBitrate
		cfg.EstimateMs += tp.EstimatedEncodeMs
	}

	if len(unmet) == 0 && cfg.TotalBitrate > ceiling {
		unmet = append(unmet, fmt.Sprintf(
			"total bitrate %d exceeds ceiling %d", cfg.TotalBitrate, ceiling))
	}
	if len(unmet) == 0 && budgetMs > 0 && cfg.EstimateMs > budgetMs {
		// Tighten quality one CRF step at a time while the floor holds.
		for step := 0; step < 40 && cfg.EstimateMs > budgetMs; step++ {
			changed := false
			for i := range cfg.Tracks {
				tp := &cfg.Tracks[i]
				if tp.Kind != "video" {
					continue
				}
				if tp.CRF < crfMax && qualityForCRF(tp.CRF+1) >= qualityFloor {
					tp.CRF++
					tp.EstimatedQuality = qualityForCRF(tp.CRF)
					tp.EstimatedEncodeMs = estimateEncodeMs(tp.OutputWidth, tp.OutputHeight, 30, tp.CRF)
					changed = true
				}
			}
			cfg.EstimateMs = 0
			for _, tp := range cfg.Tracks {
				cfg.EstimateMs += tp.EstimatedEncodeMs
			}
			if !changed {
				break
			}
		}
		if cfg.EstimateMs > budgetMs {
			unmet = append(unmet, fmt.Sprintf(
				"processing estimate %d ms exceeds budget %d ms at quality floor %.3f",
				cfg.EstimateMs, budgetMs, qualityFloor))
		}
	}

	if len(unmet) > 0 {
		cfg.Unmet = unmet
		sort.Strings(cfg.Unmet)
		return clock.Wrap(0, 0, clock.StagePlan, "constraints",
			fmt.Errorf("%w: %s", ErrUnsatisfiable, joinLines(cfg.Unmet)))
	}
	return nil
}

// collectTrackConstraints flattens per-track decisions into the config
// level so the whole rationale is available in one place.
func collectTrackConstraints(tracks []TrackPlan) []Constraint {
	var out []Constraint
	for _, tp := range tracks {
		for _, c := range tp.Constraints {
			cc := c
			cc.Name = fmt.Sprintf("track_%d.%s", tp.TrackID, c.Name)
			out = append(out, cc)
		}
	}
	return out
}

func joinLines(lines []string) string {
	out := ""
	for i, l := range lines {
		if i > 0 {
			out += "; "
		}
		out += l
	}
	return out
}
