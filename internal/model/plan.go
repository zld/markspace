package model

// Plan is the on-disk description of a generated input tree. It only carries
// legitimate editorial metadata: tracks, cut points and transitions. Fault
// injection parameters live in the fixture generator and are never written
// here, so the scanner and repair subsystems must discover damage from the
// media and RTP bytes themselves.
type Plan struct {
	Version        int          `json:"version"`
	Case           string       `json:"case"`
	Timescale      uint32       `json:"timescale"`
	SampleDuration uint32       `json:"sample_duration_ticks"`
	Tracks         []PlanTrack  `json:"tracks"`
	Cuts           []Cut        `json:"cuts"`
	Transitions    []Transition `json:"transitions"`
}

// PlanTrack describes one input track and its files.
type PlanTrack struct {
	ID      int    `json:"id"`
	Kind    string `json:"kind"` // video or audio
	Media   string `json:"media"`
	RTP     string `json:"rtp"`
	Samples int    `json:"samples"`
	Edits   []Edit `json:"edits"`
}

// Edit is one editorial segment: a run of samples from a named source. The
// edit boundaries become the boundary evidence checked during repair.
type Edit struct {
	Samples int    `json:"samples"`
	Source  string `json:"source"`
}

// Cut is a clip point, expressed as the first sample of an edit segment.
type Cut struct {
	Track       int `json:"track"`
	EditIndex   int `json:"edit_index"`
	SampleIndex int `json:"sample_index"`
}

// Transition is a transition segment between two tracks at matching edit
// boundaries.
type Transition struct {
	FromTrack int    `json:"from_track"`
	ToTrack   int    `json:"to_track"`
	Boundary  int    `json:"boundary"`
	Kind      string `json:"kind"`
}

// TrackSamples returns the number of samples in a track's edit segments.
func (t PlanTrack) TrackSamples() int {
	total := 0
	for _, e := range t.Edits {
		total += e.Samples
	}
	return total
}

// EditStarts returns the sample index at the start of every edit segment.
func (t PlanTrack) EditStarts() []int {
	starts := make([]int, 0, len(t.Edits))
	sample := 0
	for _, e := range t.Edits {
		starts = append(starts, sample)
		sample += e.Samples
	}
	return starts
}
