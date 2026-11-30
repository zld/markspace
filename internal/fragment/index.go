package fragment

import (
	"sort"
)

// TimedSample is one sample placed on the track's integer nanosecond timeline.
type TimedSample struct {
	TrackID           uint32 `json:"track_id"`
	FragmentIndex     int    `json:"fragment_index"`
	Number            int    `json:"number"`
	DataOffset        int64  `json:"data_offset"`
	Size              uint32 `json:"size"`
	DurationTicks     uint32 `json:"duration_ticks"`
	DecodeTicks       uint64 `json:"decode_ticks"`
	DecodeNS          int64  `json:"decode_ns"`
	DurationNS        int64  `json:"duration_ns"`
	CompositionOffset int64  `json:"composition_offset"`
	Sync              bool   `json:"sync"`
}

// EndNS returns the sample end time in nanoseconds.
func (s TimedSample) EndNS() int64 { return s.DecodeNS + s.DurationNS }

// TrackRun is one traf after timeline correction.
type TrackRun struct {
	FragmentIndex     int           `json:"fragment_index"`
	TrackID           uint32        `json:"track_id"`
	SequenceNumber    uint32        `json:"sequence_number"`
	BaseTicks         uint64        `json:"base_ticks"`
	OriginalBaseTicks uint64        `json:"original_base_ticks"`
	Rebased           bool          `json:"rebased"`
	Samples           []TimedSample `json:"samples"`
}

// SequenceGap records a discontinuity in mfhd sequence numbers. The
// fragment that follows the gap is kept; only the gap itself is recorded.
type SequenceGap struct {
	FragmentIndex int    `json:"fragment_index"`
	Previous      uint32 `json:"previous"`
	Found         uint32 `json:"found"`
	Missing       uint32 `json:"missing"`
	Offset        int64  `json:"offset"`
}

// Rebase records a tfdt regression and the deterministic correction applied.
type Rebase struct {
	FragmentIndex int    `json:"fragment_index"`
	TrackID       uint32 `json:"track_id"`
	BeforeTicks   uint64 `json:"before_ticks"`
	AfterTicks    uint64 `json:"after_ticks"`
	BeforeNS      int64  `json:"before_ns"`
	AfterNS       int64  `json:"after_ns"`
	Offset        int64  `json:"offset"`
	Reason        string `json:"reason"`
}

// Index is the merged fragment timeline for a whole representation.
type Index struct {
	Runs          []TrackRun        `json:"runs"`
	Gaps          []SequenceGap     `json:"gaps"`
	Rebases       []Rebase          `json:"rebases"`
	TrackEndNS    map[uint32]int64  `json:"track_end_ns"`
	TrackEndTicks map[uint32]uint64 `json:"track_end_ticks"`
	TrackStartNS  map[uint32]int64  `json:"track_start_ns"`
}

// TrackEvent is a keyframe or other sample of interest on a track.
type TrackEvent struct {
	TrackID  uint32
	TimeNS   int64
	Sync     bool
	Offset   int64
	Fragment int
}

// Keyframes returns all sync samples of a track in media order.
func (ix *Index) Keyframes(trackID uint32) []TrackEvent {
	var out []TrackEvent
	for _, run := range ix.Runs {
		if run.TrackID != trackID {
			continue
		}
		for _, s := range run.Samples {
			if s.Sync {
				out = append(out, TrackEvent{TrackID: trackID, TimeNS: s.DecodeNS, Sync: true, Offset: s.DataOffset, Fragment: s.FragmentIndex})
			}
		}
	}
	return out
}

// Samples returns all timed samples of a track in media order.
func (ix *Index) Samples(trackID uint32) []TimedSample {
	var out []TimedSample
	for _, run := range ix.Runs {
		if run.TrackID == trackID {
			out = append(out, run.Samples...)
		}
	}
	return out
}

// BuildIndex places every fragment track on its integer nanosecond timeline.
// It detects mfhd sequence gaps without dropping fragments and rebases tfdt
// regressions to the track's existing end plus one tick.
func BuildIndex(seg *Segment) (*Index, error) {
	ix := &Index{
		TrackEndNS:    map[uint32]int64{},
		TrackEndTicks: map[uint32]uint64{},
		TrackStartNS:  map[uint32]int64{},
	}
	type trackState struct {
		nextTicks uint64
		started   bool
	}
	states := map[uint32]*trackState{}
	unknownTracks := map[uint32]bool{}
	var prevSeq uint32
	var haveSeq bool

	for _, frag := range seg.Fragments {
		// mfhd is per moof, so one gap or regression is recorded per
		// fragment rather than once per track carried in that moof.
		if haveSeq {
			if frag.SequenceNumber > prevSeq+1 {
				ix.Gaps = append(ix.Gaps, SequenceGap{
					FragmentIndex: frag.Index,
					Previous:      prevSeq,
					Found:         frag.SequenceNumber,
					Missing:       frag.SequenceNumber - prevSeq - 1,
					Offset:        frag.SequenceOffset,
				})
			} else if frag.SequenceNumber <= prevSeq {
				ix.Gaps = append(ix.Gaps, SequenceGap{
					FragmentIndex: frag.Index,
					Previous:      prevSeq,
					Found:         frag.SequenceNumber,
					Missing:       0,
					Offset:        frag.SequenceOffset,
				})
			}
		}
		prevSeq = frag.SequenceNumber
		haveSeq = true

		for _, tf := range frag.Tracks {
			tr := seg.Init.Track(tf.TrackID)
			if tr == nil {
				if unknownTracks == nil {
					unknownTracks = map[uint32]bool{}
				}
				if !unknownTracks[tf.TrackID] {
					unknownTracks[tf.TrackID] = true
					ix.Rebases = append(ix.Rebases, Rebase{
						FragmentIndex: frag.Index, TrackID: tf.TrackID,
						BeforeTicks: tf.BaseDecodeTime, AfterTicks: tf.BaseDecodeTime,
						Offset: tf.TfhdOffset, Reason: "unknown track; timeline left unchanged",
					})
				}
				continue
			}
			st := states[tf.TrackID]
			if st == nil {
				st = &trackState{}
				states[tf.TrackID] = st
			}

			base := tf.BaseDecodeTime
			original := base
			rebased := false
			if tf.TfdtOffset < 0 {
				// No tfdt: continue deterministically from the track end.
				base = st.nextTicks
				original = base
			} else if st.started && base < st.nextTicks {
				base = st.nextTicks
				rebased = true
				beforeNS, _ := tr.Timeline.ToNanos(int64(original), tf.TfdtOffset)
				afterNS, _ := tr.Timeline.ToNanos(int64(base), tf.TfdtOffset)
				ix.Rebases = append(ix.Rebases, Rebase{
					FragmentIndex: frag.Index,
					TrackID:       tf.TrackID,
					BeforeTicks:   original,
					AfterTicks:    base,
					BeforeNS:      beforeNS,
					AfterNS:       afterNS,
					Offset:        tf.TfdtOffset,
					Reason:        "tfdt precedes the track end; rebased to existing duration",
				})
			}

			run := TrackRun{
				FragmentIndex:     frag.Index,
				TrackID:           tf.TrackID,
				SequenceNumber:    frag.SequenceNumber,
				BaseTicks:         base,
				OriginalBaseTicks: original,
				Rebased:           rebased,
			}
			cursor := base
			for i, s := range tf.Samples {
				ns, err := tr.Timeline.ToNanos(int64(cursor), tf.TfdtOffset)
				if err != nil {
					return nil, err
				}
				durNS, err := tr.Timeline.ToNanos(int64(s.DurationTicks), tf.TfdtOffset)
				if err != nil {
					return nil, err
				}
				ts := TimedSample{
					TrackID:           tf.TrackID,
					FragmentIndex:     frag.Index,
					Number:            i,
					DataOffset:        s.DataOffset,
					Size:              s.Size,
					DurationTicks:     s.DurationTicks,
					DecodeTicks:       cursor,
					DecodeNS:          ns,
					DurationNS:        durNS,
					CompositionOffset: s.CompositionOffset,
					Sync:              s.Sync,
				}
				if _, ok := ix.TrackStartNS[tf.TrackID]; !ok {
					ix.TrackStartNS[tf.TrackID] = ns
				}
				run.Samples = append(run.Samples, ts)
				cursor += uint64(s.DurationTicks)
			}
			st.nextTicks = cursor
			st.started = true
			ix.TrackEndTicks[tf.TrackID] = cursor
			if n := len(run.Samples); n > 0 {
				ix.TrackEndNS[tf.TrackID] = run.Samples[n-1].EndNS()
			}
			ix.Runs = append(ix.Runs, run)
		}
	}

	// The output must be byte-identical across runs; keep schedule order but
	// make map-derived slices deterministic for callers that iterate them.
	sort.SliceStable(ix.Runs, func(i, j int) bool {
		if ix.Runs[i].FragmentIndex != ix.Runs[j].FragmentIndex {
			return ix.Runs[i].FragmentIndex < ix.Runs[j].FragmentIndex
		}
		return ix.Runs[i].TrackID < ix.Runs[j].TrackID
	})
	return ix, nil
}

// FragmentTiming summarizes decode time coverage of one fragment.
type FragmentTiming struct {
	FragmentIndex int
	StartNS       int64
	EndNS         int64
}

// Timing returns the decode-time coverage of each fragment across tracks.
func (ix *Index) Timing() []FragmentTiming {
	byFrag := map[int]*FragmentTiming{}
	var order []int
	for _, run := range ix.Runs {
		ft := byFrag[run.FragmentIndex]
		if ft == nil {
			ft = &FragmentTiming{FragmentIndex: run.FragmentIndex}
			byFrag[run.FragmentIndex] = ft
			order = append(order, run.FragmentIndex)
		}
		for _, s := range run.Samples {
			if ft.StartNS == 0 || s.DecodeNS < ft.StartNS {
				ft.StartNS = s.DecodeNS
			}
			if end := s.EndNS(); end > ft.EndNS {
				ft.EndNS = end
			}
		}
	}
	sort.Ints(order)
	out := make([]FragmentTiming, 0, len(order))
	for _, idx := range order {
		out = append(out, *byFrag[idx])
	}
	return out
}

// FragmentStartNS returns the earliest decode time of a sample of the given
// track in a fragment. It is used to attach non-media evidence (such as an
// RTP anchor) to the fMP4 time that it must validate.
func (ix *Index) FragmentStartNS(fragmentIndex int, trackID uint32) (int64, bool) {
	best := int64(0)
	found := false
	for _, run := range ix.Runs {
		if run.FragmentIndex != fragmentIndex || run.TrackID != trackID {
			continue
		}
		for _, s := range run.Samples {
			if !found || s.DecodeNS < best {
				best = s.DecodeNS
				found = true
			}
		}
	}
	return best, found
}
