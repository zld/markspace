package rtptrace

import (
	"sort"

	"rtpregress/internal/fault"
)

// DefaultWindow is the reorder window in extended sequence numbers.
const DefaultWindow = 64

// Stats summarizes one reorder/reassembly pass.
type Stats struct {
	Packets    int `json:"packets"`
	Duplicates int `json:"duplicates"`
	Reordered  int `json:"reordered"`
	Lost       int `json:"lost"`
}

// Range marks an isolated anomalous byte range of the trace.
type Range struct {
	Start  int64  `json:"start"`
	End    int64  `json:"end"`
	Reason string `json:"reason"`
}

// Frame is one fully reassembled frame. Incomplete frames are never
// fabricated: they are counted as lost instead.
type Frame struct {
	Index uint32
	Data  []byte
}

// Result is the output of Process.
type Result struct {
	Frames   []Frame
	Stats    Stats
	Isolated []Range // timestamp-anomaly ranges with raw packet offsets
}

type ssrcState struct {
	cycle   uint64
	maxExt  int64
	minExt  uint64
	started bool
	seen    map[uint64]Record
}

// extend maps a 16-bit sequence number to its extended 64-bit value,
// handling wraparound in both directions relative to the running maximum.
func (s *ssrcState) extend(seq uint16) uint64 {
	base := uint64(seq) + s.cycle
	if s.started {
		if base+32768 < uint64(s.maxExt) { // forward wrap
			s.cycle += 1 << 16
			base += 1 << 16
		} else if base > uint64(s.maxExt)+32768 && s.cycle >= 1<<16 {
			base -= 1 << 16 // late packet from the previous cycle
		}
	}
	return base
}

// ordered pairs a record with its extended sequence number.
type ordered struct {
	ext uint64
	rec Record
}

// Process dedups, reorders and reassembles the trace. Duplicates count once;
// gaps older than window are lost; missing fragments are never fabricated.
func Process(path string, recs []Record, window int) (Result, error) {
	if window <= 0 {
		window = DefaultWindow
	}
	var res Result
	states := map[uint32]*ssrcState{}
	var all []ordered

	for _, rec := range recs {
		res.Stats.Packets++
		ssrc := rec.Packet.SSRC
		st := states[ssrc]
		if st == nil {
			st = &ssrcState{seen: map[uint64]Record{}, maxExt: -1}
			states[ssrc] = st
		}
		ext := st.extend(rec.Packet.SequenceNumber)
		if _, dup := st.seen[ext]; dup {
			res.Stats.Duplicates++
			continue
		}
		if st.started && int64(ext) < st.maxExt {
			res.Stats.Reordered++
		}
		st.seen[ext] = rec
		if !st.started || int64(ext) > st.maxExt {
			st.maxExt = int64(ext)
		}
		if !st.started || ext < st.minExt {
			st.minExt = ext
		}
		st.started = true
		all = append(all, ordered{ext: ext, rec: rec})
	}

	// Gap accounting per SSRC. During streaming a hole is declared lost once
	// it falls outside the reorder window; this offline pass ends with a final
	// flush, so every hole in [minExt, maxExt] is lost by end of trace.
	for _, st := range states {
		if !st.started {
			continue
		}
		for n := st.minExt; int64(n) <= st.maxExt; n++ {
			if _, ok := st.seen[n]; !ok {
				res.Stats.Lost++
			}
		}
	}

	sort.Slice(all, func(i, j int) bool { return all[i].ext < all[j].ext })
	frames, isolated, lost, err := reassemble(path, all)
	if err != nil {
		return Result{}, err
	}
	res.Stats.Lost += lost
	res.Frames = frames
	res.Isolated = isolated
	return res, nil
}

// reassemble walks packets in extended order, grouping fragments by frame.
func reassemble(path string, all []ordered) ([]Frame, []Range, int, error) {
	type frag struct {
		data []byte
		off  int64
	}
	pending := map[uint32][]frag{}
	counts := map[uint32]uint16{}
	var frames []Frame
	var isolated []Range
	lost := 0
	var prevTS uint32
	var prevOff int64
	started := false

	flush := func(idx uint32) {
		frags := pending[idx]
		got := 0
		for _, f := range frags {
			if f.data != nil {
				got++
			}
		}
		if got != int(counts[idx]) { // incomplete: count lost, never fabricate
			lost++
			delete(pending, idx)
			delete(counts, idx)
			return
		}
		var data []byte
		for _, f := range frags {
			data = append(data, f.data...)
		}
		frames = append(frames, Frame{Index: idx, Data: data})
		delete(pending, idx)
		delete(counts, idx)
	}

	for _, o := range all {
		rec := o.rec
		if started && rec.Packet.Timestamp < prevTS {
			// Timestamp anomaly: isolate the affected range, keep raw offsets.
			isolated = append(isolated, Range{Start: prevOff, End: rec.Offset,
				Reason: "rtp timestamp regressed"})
		}
		started = true
		prevTS = rec.Packet.Timestamp
		prevOff = rec.Offset

		h, fragData, err := DecodePayload(path, rec.Offset, rec.Packet.Payload)
		if err != nil {
			return nil, nil, 0, err
		}
		frags, ok := pending[h.FrameIndex]
		if !ok {
			frags = make([]frag, h.FragCount)
			pending[h.FrameIndex] = frags
			counts[h.FrameIndex] = h.FragCount
		}
		if int(h.FragCount) != len(frags) {
			return nil, nil, 0, fault.New(fault.CodeFragment, StageReassemble, path, rec.Offset,
				"frame %d fragment count changed from %d to %d",
				h.FrameIndex, len(frags), h.FragCount)
		}
		frags[h.FragIndex] = frag{data: fragData, off: rec.Offset}
	}
	for idx := range pending {
		flush(idx)
	}
	sort.Slice(frames, func(i, j int) bool { return frames[i].Index < frames[j].Index })
	return frames, isolated, lost, nil
}
