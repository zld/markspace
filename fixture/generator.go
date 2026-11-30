package fixture

import (
	"os"
	"path/filepath"

	"streamcheck/timeline"
)

// Track IDs used inside the generated fMP4 fragments.
const (
	VideoTrackID = uint32(1)
	AudioTrackID = uint32(2)
)

// RenditionSpec configures one generated rendition.
type RenditionSpec struct {
	ID     string
	Width  int
	Height int
	// DriftPPM is the gradual RTP clock skew in parts per million relative to
	// the MP4 timeline. Positive means the RTP clock runs slow.
	DriftPPM int
	SSRC     uint32
}

// NormalRenditions is the deterministic two-rendition layout. The high
// rendition's RTP clock carries a small, correctable gradual drift so the
// transform stage has real drift to measure; the low one is exact.
func NormalRenditions() []RenditionSpec {
	return []RenditionSpec{
		{ID: RenditionHigh, Width: 320, Height: 180, DriftPPM: 100, SSRC: 0x11000001},
		{ID: RenditionLow, Width: 160, Height: 90, DriftPPM: 0, SSRC: 0x11000002},
	}
}

// Layout describes everything generated for one demo run.
type Layout struct {
	Dir        string
	Renditions []RenditionSpec
	Sources    map[string]*Source
	// FragmentPayloads keeps every m4s payload stream in manifest order, for
	// the deterministic segment hash.
	FragmentPayloads [][]byte
}

func segStartVideo(seg int) uint64 { return uint64(seg * VideoTimeScale * SegmentSeconds) }
func segStartAudio(seg int) uint64 { return uint64(seg * AudioTimeScale * SegmentSeconds) }

// videoSamples builds the 30 VFR samples of one segment for one rendition.
func videoSamples(src *Source, seg int) []SampleSpec {
	out := make([]SampleSpec, FramesPerSegment)
	for i := 0; i < FramesPerSegment; i++ {
		idx := seg*FramesPerSegment + i
		out[i] = SampleSpec{Payload: src.Frames[idx].Payload, Duration: FrameDuration(idx), Keyframe: src.Frames[idx].Keyframe}
	}
	return out
}

// audioSamples builds the fixed-size audio blocks covering one segment.
func audioSamples(src *Source, seg int) []SampleSpec {
	perSeg := (AudioTimeScale * SegmentSeconds) / AudioBlock
	out := make([]SampleSpec, perSeg)
	for i := 0; i < perSeg; i++ {
		idx := seg*perSeg + i
		out[i] = SampleSpec{Payload: src.Audio[idx].Payload, Duration: AudioBlock, Keyframe: true}
	}
	return out
}

func segmentEmsg(seg int) []EmsgSpec {
	return []EmsgSpec{{
		Timescale:             VideoTimeScale,
		PresentationTimeDelta: 100,
		EventDuration:         500,
		ID:                    uint32(seg + 1),
		Scheme:                "urn:streamcheck:demo",
		Value:                 "event",
		Message:               []byte{0x65, byte(seg), 0x01},
	}}
}

// metaRecords builds the deterministic timed-metadata sidecar content. When
// damage is requested, one subtitle is placed beyond the nine-second timeline
// so validate has an out-of-bounds event to reject without admitting it to the
// manifest; the clean case contains only in-bounds cues.
func metaRecords(damage bool) []MetaRecord {
	recs := make([]MetaRecord, 0, Segments*4+1)
	for seg := 0; seg < Segments; seg++ {
		start := int64(seg * 1000 * SegmentSeconds) // millisecond native ticks
		recs = append(recs, MetaRecord{
			Tag: TagSubtitle, ID: "sub", StartTime: start + 500, EndTime: start + 2500,
			Payload: []byte(SubtitleText(seg)),
		})
		recs = append(recs, MetaRecord{
			Tag: TagChapter, ID: "ch", StartTime: start, EndTime: 0,
			Payload: []byte(ChapterTitle(seg)),
		})
		recs = append(recs, MetaRecord{
			Tag: TagID3, ID: "id3", StartTime: start + 1500, EndTime: 0,
			Payload: BuildID3(fmtID3(seg)),
		})
		recs = append(recs, MetaRecord{
			Tag: TagSEI, ID: "sei", StartTime: start, EndTime: 0,
			Payload: []byte{0x00, byte(seg)},
		})
	}
	if damage {
		recs = append(recs, MetaRecord{
			Tag: TagSubtitle, ID: "sub-oob", StartTime: 10000, EndTime: 11000,
			Payload: []byte("caption-out-of-bounds"),
		})
	}
	return recs
}

func fmtID3(seg int) string { return "id3-" + string(rune('0'+seg)) }

// writeAll renders media fragments, RTP streams and metadata for one case.
func writeAll(dir string, specs []RenditionSpec, damage bool) (*Layout, error) {
	layout := &Layout{Dir: dir, Renditions: specs, Sources: map[string]*Source{}}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	for _, spec := range specs {
		src := BuildSource(spec.ID, spec.Width, spec.Height)
		layout.Sources[spec.ID] = src
		rdir := filepath.Join(dir, spec.ID)
		if err := os.MkdirAll(rdir, 0o755); err != nil {
			return nil, err
		}
		if err := writeRenditionMedia(rdir, spec, src, layout, damage); err != nil {
			return nil, err
		}
		if err := writeRenditionRTP(rdir, spec, src, damage); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(rdir, "meta.bin"), EncodeMeta(metaRecords(damage)), 0o644); err != nil {
			return nil, err
		}
	}
	return layout, nil
}

// Stats computes the deterministic stats for the generated layout.
func (l *Layout) Stats() timeline.Stats {
	srcs := make([]*Source, 0, len(l.Renditions))
	for _, r := range l.Renditions {
		srcs = append(srcs, l.Sources[r.ID])
	}
	return ComputeStats(srcs, l.FragmentPayloads)
}
