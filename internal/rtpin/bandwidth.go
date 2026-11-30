package rtpin

// Estimator derives an adaptive reorder wait window from observed arrivals.
//
// Bandwidth is the exponentially weighted moving average of bytes per second
// measured between consecutive arrivals. The window is inversely related to
// bandwidth: a slow link gets a longer wait so late packets can still land in
// order, a fast link gets a short wait so recovery stays snappy. Window
// changes are advisory and never reorder or discard committed data.
type Estimator struct {
	alpha       float64 // EWMA smoothing factor, (0,1]
	smoothedBps float64 // 0 until the first valid gap arrives
	havePrev    bool
	prevArrival uint64
	prevOffset  uint64
}

// Tunable window bounds (nanoseconds).
const (
	minWindowNanos = 2_000_000    // 2 ms floor
	maxWindowNanos = 200_000_000  // 200 ms ceiling
	referenceBps   = 1_000_000.0  // 1 MB/s reference bandwidth
	referenceWin   = 50_000_000.0 // 50 ms window at reference bandwidth
)

// NewEstimator builds an estimator with the standard smoothing factor.
func NewEstimator() *Estimator { return &Estimator{alpha: 0.375} }

// Observe feeds one arrival. The first call only anchors the baseline.
func (e *Estimator) Observe(seg *Segment) {
	if !e.havePrev {
		e.havePrev = true
		e.prevArrival = seg.Arrival
		e.prevOffset = seg.Offset
		return
	}
	gap := int64(seg.Arrival) - int64(e.prevArrival)
	bytes := int64(seg.Offset) - int64(e.prevOffset)
	e.prevArrival = seg.Arrival
	e.prevOffset = seg.Offset
	if gap <= 0 || bytes <= 0 {
		return // retransmit / out-of-order delivery carries no rate signal
	}
	bps := float64(bytes) * 1e9 / float64(gap)
	if e.smoothedBps == 0 {
		e.smoothedBps = bps
		return
	}
	e.smoothedBps = e.alpha*bps + (1-e.alpha)*e.smoothedBps
}

// BandwidthBps returns the smoothed estimate, zero before two valid arrivals.
func (e *Estimator) BandwidthBps() float64 { return e.smoothedBps }

// WindowNanos maps bandwidth to a bounded wait window.
func (e *Estimator) WindowNanos() int64 {
	if e.smoothedBps <= 0 {
		return int64(maxWindowNanos)
	}
	w := referenceWin * referenceBps / e.smoothedBps
	if w < minWindowNanos {
		w = minWindowNanos
	}
	if w > maxWindowNanos {
		w = maxWindowNanos
	}
	return int64(w)
}
