package ts

import (
	"encoding/json"
	"fmt"
)

// Scanner snapshot: the sliding buffer and grid position are deliberately
// excluded. A checkpoint is only taken at a packet boundary the pipeline
// considers safe, so the scanner restarts at that boundary with its counters
// intact.
type scannerState struct {
	Version int    `json:"v"`
	Res     Result `json:"res"`
	NextUID uint64 `json:"next_uid"`
	Base    int64  `json:"base"`
	Locked  bool   `json:"locked"`
}

// Snapshot serializes the scanner's counters and grid state. Any bytes
// buffered but not yet parsed must be zero for a lossless resume; callers
// checkpoint between packets.
func (s *Scanner) Snapshot() ([]byte, error) {
	if len(s.buf) != 0 {
		return nil, fmt.Errorf("ts: cannot snapshot with %d buffered bytes", len(s.buf))
	}
	res := s.res
	// The engine owns the combined anomaly list; the scanner snapshot keeps
	// only counters so a restore does not duplicate events.
	res.Events = nil
	st := scannerState{
		Version: 1, Res: res, NextUID: s.nextUID, Base: s.base, Locked: s.locked,
	}
	return json.Marshal(st)
}

// Restore replaces the scanner counters with a snapshot.
func (s *Scanner) Restore(b []byte) error {
	var st scannerState
	if err := json.Unmarshal(b, &st); err != nil {
		return fmt.Errorf("ts: scanner restore: %w", err)
	}
	if st.Version != 1 {
		return fmt.Errorf("ts: scanner snapshot version %d", st.Version)
	}
	s.res = st.Res
	s.nextUID = st.NextUID
	s.base = st.Base
	s.locked = st.Locked
	s.buf = nil
	return nil
}

type ccStateDTO struct {
	Have        bool   `json:"have"`
	Last        uint8  `json:"last"`
	LastOrdinal uint64 `json:"last_ordinal"`
	LastOffset  int64  `json:"last_offset"`
	DupStreak   uint32 `json:"dup_streak"`
}

type continuityState struct {
	Version int                   `json:"v"`
	Stats   ContinuityStats       `json:"stats"`
	PerPID  map[string]ccStateDTO `json:"per_pid"`
}

// Snapshot serializes the continuity analyzer's per-PID expectations.
func (c *Continuity) Snapshot() ([]byte, error) {
	st := continuityState{Version: 1, Stats: c.stats, PerPID: make(map[string]ccStateDTO, len(c.perPID))}
	for pid, s := range c.perPID {
		st.PerPID[fmt.Sprintf("%d", pid)] = ccStateDTO{
			Have: s.have, Last: s.last, LastOrdinal: s.lastOrdinal,
			LastOffset: s.lastOffset, DupStreak: s.dupStreak,
		}
	}
	return json.Marshal(st)
}

// Restore replaces the continuity analyzer state with a snapshot.
func (c *Continuity) Restore(b []byte) error {
	var st continuityState
	if err := json.Unmarshal(b, &st); err != nil {
		return fmt.Errorf("ts: continuity restore: %w", err)
	}
	if st.Version != 1 {
		return fmt.Errorf("ts: continuity snapshot version %d", st.Version)
	}
	c.stats = st.Stats
	c.perPID = make(map[int]*ccState, len(st.PerPID))
	for k, v := range st.PerPID {
		var pid int
		if _, err := fmt.Sscanf(k, "%d", &pid); err != nil {
			return fmt.Errorf("ts: continuity pid %q: %w", k, err)
		}
		c.perPID[pid] = &ccState{
			have: v.Have, last: v.Last, lastOrdinal: v.LastOrdinal,
			lastOffset: v.LastOffset, dupStreak: v.DupStreak,
		}
	}
	return nil
}

type pcrState struct {
	Version   int         `json:"v"`
	PID       int         `json:"pid"`
	Adopted   bool        `json:"adopted"`
	BaseNS    int64       `json:"base_ns"`
	HasBase   bool        `json:"has_base"`
	Stats     PCRStats    `json:"stats"`
	Unwrapped uint64      `json:"unwrapped_acc"`
	LastRaw   uint64      `json:"last_raw"`
	Started   bool        `json:"started"`
	Samples   []PCRSample `json:"samples"`
}

// Snapshot serializes the PCR unwrapper, its stats and its timeline samples.
func (a *PCRAnalyzer) Snapshot() ([]byte, error) {
	// A bounded tail of samples is enough to interpolate any event in the
	// next checkpoint interval; it also keeps a block from growing with
	// the length of the stream.
	samples := a.samples
	const keep = 512
	if len(samples) > keep {
		samples = samples[len(samples)-keep:]
	}
	st := pcrState{
		Version: 1, PID: a.pid, Adopted: a.adopted, BaseNS: a.baseNS,
		HasBase: a.hasBase, Stats: a.stats, Samples: samples,
	}
	st.Unwrapped, st.LastRaw, st.Started = a.unw.State()
	return json.Marshal(st)
}

// Restore replaces the PCR analyzer state with a snapshot.
func (a *PCRAnalyzer) Restore(b []byte) error {
	var st pcrState
	if err := json.Unmarshal(b, &st); err != nil {
		return fmt.Errorf("ts: pcr restore: %w", err)
	}
	if st.Version != 1 {
		return fmt.Errorf("ts: pcr snapshot version %d", st.Version)
	}
	a.stats = st.Stats
	a.samples = st.Samples
	a.pid = st.PID
	a.adopted = st.Adopted
	a.baseNS = st.BaseNS
	a.hasBase = st.HasBase
	a.unw.SetState(st.Unwrapped, st.LastRaw, st.Started)
	if n := len(a.samples); n > 0 {
		a.lastNS = a.samples[n-1].TimeNS
		a.seen = true
	}
	return nil
}
