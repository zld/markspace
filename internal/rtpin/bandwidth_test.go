package rtpin

import "testing"

func TestEstimatorBoundedWindow(t *testing.T) {
	e := NewEstimator()
	if w := e.WindowNanos(); w != maxWindowNanos {
		t.Fatalf("initial window = %d, want max %d", w, maxWindowNanos)
	}
	// Two valid observations establish a rate.
	e.Observe(seg(0, 0, "a"))
	e.Observe(seg(1000, 1_000_000, "a")) // 1000 B/ms = 1 MB/s
	if e.BandwidthBps() <= 0 {
		t.Fatal("bandwidth should be positive after two arrivals")
	}
	w := e.WindowNanos()
	if w < minWindowNanos || w > maxWindowNanos {
		t.Fatalf("window %d outside bounds", w)
	}
	// At 1 MB/s == reference, window should sit near the reference window.
	if w > int64(referenceWin*1.1) || w < int64(referenceWin*0.9) {
		t.Fatalf("window %d not near reference %.0f", w, referenceWin)
	}
}

func TestEstimatorIgnoresGaps(t *testing.T) {
	e := NewEstimator()
	e.Observe(seg(100, 1000, "a"))
	e.Observe(seg(50, 2000, "a"))  // negative byte delta: no rate signal
	e.Observe(seg(200, 2000, "a")) // zero time gap: no rate signal
	if e.BandwidthBps() != 0 {
		t.Fatalf("invalid gaps must not establish bandwidth, got %f", e.BandwidthBps())
	}
}

func TestEstimatorClampsToBounds(t *testing.T) {
	fast := NewEstimator()
	fast.Observe(seg(0, 0, "a"))
	fast.Observe(seg(1_000_000, 1, "a")) // ~1 TB/s
	if w := fast.WindowNanos(); w != minWindowNanos {
		t.Fatalf("extreme bandwidth must clamp to min window, got %d", w)
	}
	slow := NewEstimator()
	slow.Observe(seg(0, 0, "a"))
	slow.Observe(seg(1, 10_000_000_000, "a")) // 0.1 B/s
	if w := slow.WindowNanos(); w != maxWindowNanos {
		t.Fatalf("tiny bandwidth must clamp to max window, got %d", w)
	}
}
