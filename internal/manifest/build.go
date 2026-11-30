// Package manifest turns parsed representations into a deterministic
// multi-bitrate manifest with per-segment SHA-256 hashes.
//
// Output is byte-stable across runs: slices are sorted, maps are rendered
// with sorted keys by encoding/json, and no timestamps or random values are
// recorded. Segment hashes are computed from the actual input bytes.
package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"

	"avcheck/internal/align"
	"avcheck/internal/audio"
	"avcheck/internal/clock"
	"avcheck/internal/fault"
	"avcheck/internal/fragment"
	"avcheck/internal/video"
)

// AudioPlan is the normalize outcome for one audio track.
type AudioPlan struct {
	TrackID       uint32              `json:"track_id"`
	Normalization audio.Normalization `json:"normalization"`
}

// ColorPlan records the baseline color, conflicts and their source offsets.
type ColorPlan struct {
	TrackID    uint32           `json:"track_id"`
	Resolution video.Resolution `json:"resolution"`
}

// Representation is one bitrate variant.
type Representation struct {
	Name           string           `json:"name"`
	VideoTrackID   uint32           `json:"video_track_id"`
	AudioTrackID   uint32           `json:"audio_track_id"`
	VideoTimescale uint32           `json:"video_timescale"`
	TickNS         int64            `json:"tick_ns"`
	Width          uint16           `json:"width"`
	Height         uint16           `json:"height"`
	Colors         ColorPlan        `json:"colors"`
	Audio          AudioPlan        `json:"audio"`
	Keyframes      []align.Keyframe `json:"keyframes"`
}

// ByteRange is the source byte span contributing to a segment.
type ByteRange struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	Bytes int64 `json:"bytes"`
}

// FragmentHash is the SHA-256 of one fragment's moof+mdat bytes.
type FragmentHash struct {
	Index  int    `json:"index"`
	Start  int64  `json:"start"`
	End    int64  `json:"end"`
	Sha256 string `json:"sha256"`
}

// Segment is one output segment with per-representation byte ranges and
// hashes.
type Segment struct {
	Index        int                       `json:"index"`
	StartNS      int64                     `json:"start_ns"`
	EndNS        int64                     `json:"end_ns"`
	Ticks        []align.TickRef           `json:"ticks"`
	Hashes       map[string]string         `json:"hashes"`
	ByteRanges   map[string]ByteRange      `json:"byte_ranges"`
	FragmentHash map[string][]FragmentHash `json:"fragment_hashes"`
	Sha256       string                    `json:"sha256"`
}

// Gap is a retained hole where a fragment was isolated as corrupt.
type Gap struct {
	Representation string `json:"representation"`
	FragmentIndex  int    `json:"fragment_index"`
	StartNS        int64  `json:"start_ns"`
	EndNS          int64  `json:"end_ns"`
	Reason         string `json:"reason"`
	Offset         int64  `json:"offset"`
}

// Manifest is the whole multi-bitrate output.
type Manifest struct {
	Version          int                    `json:"version"`
	Group            string                 `json:"group"`
	MovieTimescale   uint32                 `json:"movie_timescale"`
	Representations  []Representation       `json:"representations"`
	Segments         []Segment              `json:"segments"`
	Alignment        align.Result           `json:"alignment"`
	Gaps             []Gap                  `json:"gaps"`
	GapCount         int                    `json:"gap_count"`
	CorruptFragments int                    `json:"corrupt_fragments"`
	Faults           []fragment.FaultRecord `json:"faults"`
	Rebases          []fragment.Rebase      `json:"rebases"`
	SequenceGaps     []fragment.SequenceGap `json:"sequence_gaps"`
	Anchor           align.AnchorReport     `json:"rtp_anchors"`
}

// Input is one parsed representation plus the raw bytes it came from.
type Input struct {
	Name              string
	Data              []byte
	Segment           *fragment.Segment
	Index             *fragment.Index
	Anchors           []align.Anchor
	AnchorToleranceNS int64
}

// fragSpan is the byte and time coverage of one good fragment.
type fragSpan struct {
	index   int
	startNS int64
	endNS   int64
	start   int64
	end     int64
}

// representationState carries per-input data needed for segment hashing.
type representationState struct {
	input Input
	spans []fragSpan
}

// Build assembles the manifest for every representation.
func Build(inputs []Input) (*Manifest, error) {
	if len(inputs) == 0 {
		return nil, fault.New(fault.StageManifest, fault.ReasonInvalidArgument, -1,
			"no representations to manifest")
	}
	sorted := append([]Input(nil), inputs...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	m := &Manifest{Version: 1}
	states := make([]representationState, 0, len(sorted))
	var alignInputs []align.Representation
	var allAnchors []align.Anchor
	var tolerance int64
	commonEnd := int64(0)
	commonEndSet := false

	for _, in := range sorted {
		if in.Segment == nil {
			return nil, fault.New(fault.StageManifest, fault.ReasonInvalidArgument, -1,
				"representation %q has no parsed segment", in.Name)
		}
		ix := in.Index
		if ix == nil {
			var err error
			ix, err = fragment.BuildIndex(in.Segment)
			if err != nil {
				return nil, err
			}
		}
		if m.MovieTimescale == 0 {
			m.MovieTimescale = in.Segment.Init.MovieTimescale
		}
		rep, keys, err := buildRepresentation(in, ix)
		if err != nil {
			return nil, err
		}
		m.Representations = append(m.Representations, rep)
		alignInputs = append(alignInputs, align.Representation{
			Name: rep.Name, Timescale: rep.VideoTimescale, TickNS: rep.TickNS, Keyframes: keys,
		})
		spans := buildSpans(in.Segment, ix, rep.VideoTrackID)
		states = append(states, representationState{input: in, spans: spans})
		// The representation's own media end is the end of its last good
		// span; the shared end is the earliest among representations.
		if n := len(spans); n > 0 {
			if end := spans[n-1].endNS; !commonEndSet || end < commonEnd {
				commonEnd = end
				commonEndSet = true
			}
		}
		m.Faults = append(m.Faults, in.Segment.Faults...)
		m.Rebases = append(m.Rebases, ix.Rebases...)
		m.SequenceGaps = append(m.SequenceGaps, ix.Gaps...)
		m.CorruptFragments += len(in.Segment.Faults)
		m.Gaps = append(m.Gaps, buildGaps(in, ix)...)
		for _, a := range in.Anchors {
			allAnchors = append(allAnchors, a)
		}
		if in.AnchorToleranceNS > tolerance {
			tolerance = in.AnchorToleranceNS
		}
	}
	if !commonEndSet {
		return nil, fault.New(fault.StageManifest, fault.ReasonNoKeyframe, -1,
			"representations have no media to segment")
	}

	applyAudioTargets(m)

	res, err := align.CommonBoundaries(alignInputs)
	if err != nil {
		return nil, err
	}
	m.Alignment = res
	m.Segments, err = buildSegments(res, states, commonEnd)
	if err != nil {
		return nil, err
	}
	m.GapCount = len(m.Gaps)

	if len(allAnchors) > 0 {
		report, err := align.CheckAnchors(allAnchors, tolerance)
		if err != nil {
			return nil, err
		}
		m.Anchor = report
	}
	sortManifest(m)
	return m, nil
}

// buildRepresentation extracts track metadata and video keyframes.
func buildRepresentation(in Input, ix *fragment.Index) (Representation, []align.Keyframe, error) {
	seg := in.Segment
	var rep Representation
	rep.Name = in.Name
	var videoTrack *fragment.TrackInfo
	for _, tr := range seg.Init.Tracks {
		switch {
		case tr.Handler == "vide" && videoTrack == nil:
			videoTrack = tr
		case tr.Handler == "soun" && rep.AudioTrackID == 0:
			rep.AudioTrackID = tr.TrackID
		}
	}
	if videoTrack == nil {
		return rep, nil, fault.New(fault.StageManifest, fault.ReasonMissingBox, -1,
			"representation %q has no video track", in.Name)
	}
	rep.VideoTrackID = videoTrack.TrackID
	rep.VideoTimescale = videoTrack.Timescale
	rep.TickNS, _ = videoTrack.Timeline.TickNanos()
	rep.Width, rep.Height = videoTrack.Width, videoTrack.Height

	observations := append([]video.Color(nil), videoTrack.Colors...)
	for _, frag := range seg.Fragments {
		for _, tf := range frag.Tracks {
			if tf.TrackID == videoTrack.TrackID {
				observations = append(observations, tf.Colors...)
			}
		}
	}
	colorRes, err := video.Resolve(observations)
	if err != nil {
		return rep, nil, err
	}
	rep.Colors = ColorPlan{TrackID: videoTrack.TrackID, Resolution: colorRes}

	if rep.AudioTrackID != 0 {
		at := seg.Init.Track(rep.AudioTrackID)
		norm, err := audio.Normalize(audio.Track{
			ChannelCount: at.ChannelCount,
			Chnl:         at.Chnl,
			Rates:        []audio.SampleRate{{Hz: at.SampleRateHz, Offset: at.SampleEntryOffset}},
		})
		if err != nil {
			return rep, nil, err
		}
		rep.Audio = AudioPlan{TrackID: at.TrackID, Normalization: norm}
	}

	for _, kf := range ix.Keyframes(videoTrack.TrackID) {
		rep.Keyframes = append(rep.Keyframes, align.Keyframe{
			TimeNS: kf.TimeNS, DataOffset: kf.Offset, Fragment: kf.Fragment,
		})
	}
	return rep, rep.Keyframes, nil
}

// applyAudioTargets makes every representation declare one shared target
// audio layout and rate (the first representation in name order). Rate
// differences become explicit rational mappings.
func applyAudioTargets(m *Manifest) {
	if len(m.Representations) == 0 {
		return
	}
	// The shared target is deterministic and lossless where possible: the
	// layout with the most channels and the highest declared sample rate.
	target := m.Representations[0].Audio.Normalization
	for _, r := range m.Representations[1:] {
		norm := r.Audio.Normalization
		if norm.TargetLayout.Count() > target.TargetLayout.Count() {
			target.TargetLayout = norm.TargetLayout
		}
		if norm.TargetRate > target.TargetRate {
			target.TargetRate = norm.TargetRate
		}
	}
	for i := range m.Representations {
		norm := &m.Representations[i].Audio.Normalization
		if norm.TargetLayout.Name == "" {
			continue
		}
		// Speaker mapping is explicit: every target speaker names the source
		// speaker that feeds it and the action taken.
		norm.TargetLayout = target.TargetLayout
		norm.TargetRate = target.TargetRate
		source := map[string]string{}
		for _, ch := range norm.Channels {
			source[ch.Speaker] = ch.Source
		}
		mapped := make([]audio.MappedChannel, 0, len(target.TargetLayout.Channels))
		for idx, sp := range target.TargetLayout.Channels {
			src, ok := source[sp]
			action := "keep"
			switch {
			case !ok:
				src = ""
				action = "silence"
			case norm.SourceLayout.Name != target.TargetLayout.Name:
				action = "remap"
			}
			mapped = append(mapped, audio.MappedChannel{Index: idx, Speaker: sp, Source: src, Action: action})
		}
		norm.Channels = mapped

		mappings := norm.Rates[:0]
		for _, r := range norm.Rates {
			if r.FromHz != target.TargetRate {
				mappings = append(mappings, r)
			}
		}
		norm.Rates = mappings
		if norm.SourceRate != target.TargetRate {
			norm.Rates = append(norm.Rates, audio.RateMapping{
				FromHz: norm.SourceRate,
				ToHz:   target.TargetRate,
				Ratio:  clock.ResampleRatio(norm.SourceRate, target.TargetRate),
			})
		}
		if len(norm.Rates) > 0 {
			norm.Notes = append(norm.Notes, "mapped to the representation baseline rate")
		}
	}
}

// buildSpans computes the time and byte coverage of each good fragment.
// Time comes from the video track so that segments, which are cut at video
// keyframes, line up with fragment boundaries; audio tracks may start a
// little earlier or later within the same fragment.
func buildSpans(seg *fragment.Segment, ix *fragment.Index, trackID uint32) []fragSpan {
	byFrag := map[int]*fragSpan{}
	var order []int
	for _, run := range ix.Runs {
		if run.TrackID != trackID {
			continue
		}
		sp := byFrag[run.FragmentIndex]
		if sp == nil {
			sp = &fragSpan{index: run.FragmentIndex, startNS: 1<<63 - 1, endNS: -1}
			byFrag[run.FragmentIndex] = sp
			order = append(order, run.FragmentIndex)
		}
		for _, s := range run.Samples {
			if s.DecodeNS < sp.startNS {
				sp.startNS = s.DecodeNS
			}
			if e := s.EndNS(); e > sp.endNS {
				sp.endNS = e
			}
		}
	}
	// Byte ranges span the whole fragment (moof and mdat payload), which is
	// what a packager would copy.
	fragByIndex := map[int]*fragment.Fragment{}
	for _, f := range seg.Fragments {
		fragByIndex[f.Index] = f
	}
	sort.Ints(order)
	out := make([]fragSpan, 0, len(order))
	for _, idx := range order {
		sp := byFrag[idx]
		if sp.startNS == 1<<63-1 {
			continue
		}
		f := fragByIndex[idx]
		if f == nil {
			continue
		}
		sp.start = f.MoofOffset
		sp.end = f.MdatPayloadOffset + f.MdatSize
		out = append(out, *sp)
	}
	return out
}

// gapTrackID picks the track whose timing best represents the media clock
// for gap estimation: the first video track, or the first track at all.
func gapTrackID(seg *fragment.Segment) uint32 {
	for _, tr := range seg.Init.Tracks {
		if tr.Handler == "vide" {
			return tr.TrackID
		}
	}
	if len(seg.Init.Tracks) > 0 {
		return seg.Init.Tracks[0].TrackID
	}
	return 0
}

// buildGaps estimates the time hole left by each isolated fragment from the
// surrounding good fragments.
func buildGaps(in Input, ix *fragment.Index) []Gap {
	if len(in.Segment.Faults) == 0 {
		return nil
	}
	spans := buildSpans(in.Segment, ix, gapTrackID(in.Segment))
	known := map[int]bool{}
	for _, sp := range spans {
		known[sp.index] = true
	}
	var out []Gap
	seen := map[int]bool{}
	for _, f := range in.Segment.Faults {
		if f.Fragment < 0 || seen[f.Fragment] {
			continue
		}
		seen[f.Fragment] = true
		g := Gap{
			Representation: in.Name,
			FragmentIndex:  f.Fragment,
			Reason:         f.Reason,
			Offset:         f.Offset,
		}
		var prev, next *fragSpan
		for i := range spans {
			sp := &spans[i]
			if sp.index < f.Fragment && (prev == nil || sp.index > prev.index) {
				prev = sp
			}
			if sp.index > f.Fragment && (next == nil || sp.index < next.index) {
				next = sp
			}
		}
		duration := int64(0)
		switch {
		case prev != nil:
			duration = prev.endNS - prev.startNS
			g.StartNS = prev.endNS
		case next != nil && next.startNS > 0:
			duration = next.endNS - next.startNS
			g.StartNS = next.startNS - duration
		}
		if next != nil {
			g.EndNS = next.startNS
		} else {
			g.EndNS = g.StartNS + duration
		}
		if g.EndNS < g.StartNS {
			g.EndNS = g.StartNS
		}
		out = append(out, g)
	}
	return out
}

// buildSegments assigns per-representation byte ranges and hashes.
func buildSegments(res align.Result, states []representationState, endNS int64) ([]Segment, error) {
	base := res.Segments(endNS)
	segs := make([]Segment, len(base))
	for i := range base {
		segs[i] = Segment{
			Index:   base[i].Index,
			StartNS: base[i].StartNS,
			EndNS:   base[i].EndNS,
			Ticks:   base[i].Ticks,
		}
		seg := &segs[i]
		seg.Hashes = map[string]string{}
		seg.ByteRanges = map[string]ByteRange{}
		seg.FragmentHash = map[string][]FragmentHash{}
		names := make([]string, 0, len(states))
		for _, st := range states {
			names = append(names, st.input.Name)
		}
		sort.Strings(names)
		byName := map[string]representationState{}
		for _, st := range states {
			byName[st.input.Name] = st
		}
		overall := sha256.New()
		for _, name := range names {
			st := byName[name]
			// A fragment belongs to the segment that starts at or before
			// its first video sample and before the segment end.
			var selected []fragSpan
			for _, sp := range st.spans {
				if sp.startNS >= seg.StartNS && sp.startNS < seg.EndNS {
					selected = append(selected, sp)
				}
			}
			if len(selected) == 0 {
				continue
			}
			data := st.input.Data
			var fh []FragmentHash
			for _, sp := range selected {
				if sp.start < 0 || sp.end > int64(len(data)) || sp.end < sp.start {
					return nil, fault.New(fault.StageManifest, fault.ReasonLengthOverflow, sp.start,
						"fragment %d byte range [%d,%d) is outside %s",
						sp.index, sp.start, sp.end, name)
				}
				sum := sha256.Sum256(data[sp.start:sp.end])
				fh = append(fh, FragmentHash{
					Index: sp.index, Start: sp.start, End: sp.end,
					Sha256: hex.EncodeToString(sum[:]),
				})
			}
			seg.FragmentHash[name] = fh
			br := ByteRange{Start: selected[0].start, End: selected[len(selected)-1].end}
			br.Bytes = br.End - br.Start
			if br.Start < 0 || br.End > int64(len(data)) || br.End < br.Start {
				return nil, fault.New(fault.StageManifest, fault.ReasonLengthOverflow, br.Start,
					"segment byte range [%d,%d) is outside %s", br.Start, br.End, name)
			}
			seg.ByteRanges[name] = br
			sum := sha256.Sum256(data[br.Start:br.End])
			seg.Hashes[name] = hex.EncodeToString(sum[:])
			overall.Write([]byte(name))
			overall.Write([]byte{0})
			overall.Write(sum[:])
		}
		seg.Sha256 = hex.EncodeToString(overall.Sum(nil))
	}
	return segs, nil
}

// Marshal renders the manifest as indented JSON with a trailing newline.
func (m *Manifest) Marshal() ([]byte, error) {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, fault.Wrap(fault.StageManifest, fault.ReasonIO, -1, err)
	}
	return append(data, '\n'), nil
}

// sortManifest makes slice order stable.
func sortManifest(m *Manifest) {
	sort.SliceStable(m.Representations, func(i, j int) bool {
		return m.Representations[i].Name < m.Representations[j].Name
	})
	sort.SliceStable(m.Gaps, func(i, j int) bool {
		if m.Gaps[i].FragmentIndex != m.Gaps[j].FragmentIndex {
			return m.Gaps[i].FragmentIndex < m.Gaps[j].FragmentIndex
		}
		return m.Gaps[i].Representation < m.Gaps[j].Representation
	})
	sort.SliceStable(m.Faults, func(i, j int) bool {
		if m.Faults[i].Fragment != m.Faults[j].Fragment {
			return m.Faults[i].Fragment < m.Faults[j].Fragment
		}
		return m.Faults[i].Offset < m.Faults[j].Offset
	})
	sort.SliceStable(m.Rebases, func(i, j int) bool {
		if m.Rebases[i].FragmentIndex != m.Rebases[j].FragmentIndex {
			return m.Rebases[i].FragmentIndex < m.Rebases[j].FragmentIndex
		}
		return m.Rebases[i].TrackID < m.Rebases[j].TrackID
	})
	sort.SliceStable(m.SequenceGaps, func(i, j int) bool {
		return m.SequenceGaps[i].FragmentIndex < m.SequenceGaps[j].FragmentIndex
	})
}
