package ts

import (
	"errors"
	"fmt"

	"tsregress/internal/clock"
	"tsregress/internal/fault"
)

// PCRStats counts PCR anomalies.
type PCRStats struct {
	Count       uint64
	Wraps       uint64
	Regressions uint64
	Overflows   uint64
	Missing     uint64
}

// PCRSample is one decoded program clock reference placed on the shared
// integer time base.
type PCRSample struct {
	Ordinal   uint64
	Offset    int64
	PID       int
	Raw       uint64
	Unwrapped uint64
	TimeNS    int64
	Kind      string // "first", "cont", "wrap"
}

// PCRAnalyzer unwraps the 33-bit PCR base of one program into monotonic
// nanosecond time. It requires an unbroken continuity counter on the PCR PID
// for a PCR to be trusted: a PCR carried in a packet after a counter break
// could belong to either side of the gap.
type PCRAnalyzer struct {
	unw     *clock.Unwrapper
	pid     int
	opts    ScanOptions
	samples []PCRSample
	stats   PCRStats
	events  []fault.Event
	lastNS  int64
	seen    bool
	adopted bool
	// baseNS is the absolute nanosecond time of the first accepted sample.
	// Reported times are relative to it so the shared timeline starts at
	// zero no matter how high the original PCR base was.
	baseNS  int64
	hasBase bool
}

// NewPCRAnalyzer returns an analyzer for pcrPID.
func NewPCRAnalyzer(pcrPID int, opts ScanOptions) *PCRAnalyzer {
	return &PCRAnalyzer{
		unw:  clock.NewUnwrapper(clock.PCRModulus, clock.MHz90k),
		pid:  pcrPID,
		opts: opts,
	}
}

// AdoptPID locks the analyzer onto pid if it has not yet accepted a sample.
// The engine calls this for the first PCR-carrying packet, which is more
// reliable than trusting a PMT that may arrive later in the stream.
func (a *PCRAnalyzer) AdoptPID(pid int) bool {
	if len(a.samples) > 0 || a.adopted {
		return a.pid == pid
	}
	a.pid = pid
	a.adopted = true
	return true
}

// PID returns the PID the analyzer is locked to.
func (a *PCRAnalyzer) PID() int { return a.pid }

// Stats returns the running counters.
func (a *PCRAnalyzer) Stats() PCRStats { return a.stats }

// Events returns every PCR anomaly observed so far.
func (a *PCRAnalyzer) Events() []fault.Event {
	out := make([]fault.Event, len(a.events))
	copy(out, a.events)
	return out
}

// EmitNew appends every not-yet-emitted event to dst and clears the
// analyzer's own list.
func (a *PCRAnalyzer) EmitNew(dst []fault.Event) []fault.Event {
	dst = append(dst, a.events...)
	a.events = a.events[:0]
	return dst
}

// Samples returns a copy of every accepted sample in order.
func (a *PCRAnalyzer) Samples() []PCRSample {
	out := make([]PCRSample, len(a.samples))
	copy(out, a.samples)
	return out
}

func (a *PCRAnalyzer) emit(ev fault.Event) {
	a.events = append(a.events, ev)
	if a.opts.OnEvent != nil {
		a.opts.OnEvent(ev)
	}
}

// Observe consumes a packet. It returns true when the packet contributed a
// PCR sample.
func (a *PCRAnalyzer) Observe(p Packet) bool {
	if !p.SyncOK || !p.PCRKnown || p.PID != a.pid {
		return false
	}
	a.stats.Count++
	unwrapped, kind, err := a.unw.Unwrap(p.PCR)
	if errors.Is(err, clock.ErrPCRRegression) {
		a.stats.Regressions++
		a.emit(fault.Event{
			Code: fault.CodePCRRegressive, Source: fault.SourcePCR, Severity: fault.SevError,
			Recovery: fault.RecoveredContinued, PID: p.PID, PIDKnown: true,
			PacketOffset: p.Offset, Ordinal: p.Ordinal,
			Span:   fault.Interval{Start: p.Ordinal, End: p.Ordinal + 1},
			Detail: fmt.Sprintf("pcr rejected: %v", err),
			Extra:  map[string]string{"raw": fmt.Sprintf("%d", p.PCR)},
		})
		return false
	}
	if err != nil {
		a.stats.Overflows++
		a.emit(fault.Event{
			Code: fault.CodePCROverflow, Source: fault.SourcePCR, Severity: fault.SevError,
			Recovery: fault.RecoveredContinued, PID: p.PID, PIDKnown: true,
			PacketOffset: p.Offset, Ordinal: p.Ordinal,
			Span:   fault.Interval{Start: p.Ordinal, End: p.Ordinal + 1},
			Detail: fmt.Sprintf("pcr %d rejected: %v", p.PCR, err),
			Extra:  map[string]string{"raw": fmt.Sprintf("%d", p.PCR)},
		})
		return false
	}
	absNS := clock.ToNanoseconds(unwrapped)
	if !a.hasBase {
		a.baseNS = absNS
		a.hasBase = true
	}
	ns := absNS - a.baseNS
	if kind == "wrap" {
		a.stats.Wraps++
		a.emit(fault.Event{
			Code: fault.CodePCRWrap, Source: fault.SourcePCR, Severity: fault.SevInfo,
			Recovery: fault.RecoveredContinued, PID: p.PID, PIDKnown: true,
			PacketOffset: p.Offset, Ordinal: p.Ordinal,
			Span:   fault.Interval{Start: p.Ordinal, End: p.Ordinal + 1},
			TimeNS: ns, TimeKnown: true,
			Detail: fmt.Sprintf("pcr wrapped at %d -> %d (unwrapped %d)", p.PCR, p.PCR, unwrapped),
			Extra:  map[string]string{"raw": fmt.Sprintf("%d", p.PCR)},
		})
	}
	if a.seen && ns < a.lastNS {
		// The unwrapper guarantees monotonicity; this guards against a
		// future change and keeps the invariant loud.
		a.stats.Regressions++
		a.emit(fault.Event{
			Code: fault.CodePCRRegressive, Source: fault.SourcePCR, Severity: fault.SevError,
			Recovery: fault.RecoveredContinued, PID: p.PID, PIDKnown: true,
			PacketOffset: p.Offset, Ordinal: p.Ordinal,
			Span:   fault.Interval{Start: p.Ordinal, End: p.Ordinal + 1},
			TimeNS: ns, TimeKnown: true,
			Detail: fmt.Sprintf("pcr went backwards by %d ns", a.lastNS-ns),
			Extra:  map[string]string{"previous_ns": fmt.Sprintf("%d", a.lastNS)},
		})
	}
	a.seen = true
	a.adopted = true
	a.lastNS = ns
	a.samples = append(a.samples, PCRSample{
		Ordinal: p.Ordinal, Offset: p.Offset, PID: p.PID,
		Raw: p.PCR, Unwrapped: unwrapped, TimeNS: ns, Kind: kind,
	})
	return true
}

// FirstNS returns the first accepted sample's time and whether one exists.
func (a *PCRAnalyzer) FirstNS() (int64, bool) {
	if len(a.samples) == 0 {
		return 0, false
	}
	return a.samples[0].TimeNS, true
}

// LastNS returns the last accepted sample's time and whether one exists.
func (a *PCRAnalyzer) LastNS() (int64, bool) {
	if len(a.samples) == 0 {
		return 0, false
	}
	return a.samples[len(a.samples)-1].TimeNS, true
}

// DurationNS returns the span covered by accepted PCRs.
func (a *PCRAnalyzer) DurationNS() (int64, bool) {
	if len(a.samples) < 2 {
		return 0, false
	}
	return a.samples[len(a.samples)-1].TimeNS - a.samples[0].TimeNS, true
}
