package boundary

import (
	"errors"
	"testing"

	"mediad/internal/clock"
	"mediad/internal/model"
)

func scale90k() clock.Rational { return clock.Rational{Num: clock.MediaRate, Den: 90000} }

func TestResolveBasicMapping(t *testing.T) {
	m, err := NewMapper(1, scale90k())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Begin(100, 1000, 0); err != nil {
		t.Fatal(err)
	}
	r, err := m.Resolve(100, 1090, 100)
	if err != nil {
		t.Fatal(err)
	}
	if r.UnifiedTS != 90 || r.RawTS != 1090 || r.RawOffset != 100 || r.WrapHappened {
		t.Fatalf("unexpected resolve: %+v", r)
	}
}

func TestResolveBeforeBeginFails(t *testing.T) {
	m, _ := NewMapper(1, scale90k())
	_, err := m.Resolve(1, 2, 3)
	var se *model.Error
	if !errors.As(err, &se) || se.Stage != model.StageBoundary || se.Offset != 3 {
		t.Fatalf("want structured offset error, got %v", err)
	}
}

func TestUnknownSSRCRejected(t *testing.T) {
	m, _ := NewMapper(1, scale90k())
	_, _ = m.Begin(100, 0, 0)
	_, err := m.Resolve(999, 10, 55)
	if !errors.Is(err, ErrUnknownSSRC) {
		t.Fatalf("want ErrUnknownSSRC, got %v", err)
	}
}

func TestWraparoundExpandsContinuously(t *testing.T) {
	m, _ := NewMapper(1, scale90k())
	_, _ = m.Begin(100, 0xFFFFFFF0, 0)
	r1, err := m.Resolve(100, 0xFFFFFFF8, 10)
	if err != nil {
		t.Fatal(err)
	}
	if r1.ExpandedTS != 8 || r1.WrapHappened {
		t.Fatalf("pre-wrap resolve wrong: %+v", r1)
	}
	r2, err := m.Resolve(100, 8, 20) // wraps: 0xFFFFFFF8 + 16 == 2^32 + 8
	if err != nil {
		t.Fatal(err)
	}
	if !r2.WrapHappened {
		t.Fatal("wrap must be flagged")
	}
	if r2.ExpandedTS != 24 {
		t.Fatalf("expanded across wrap = %d, want 24", r2.ExpandedTS)
	}
	if m.Current().WrapCount != 1 {
		t.Fatalf("wrap count = %d, want 1", m.Current().WrapCount)
	}
	// Unified timeline must keep increasing across the wrap.
	if r2.UnifiedTS <= r1.UnifiedTS {
		t.Fatalf("unified time rewound across wrap: %d -> %d", r1.UnifiedTS, r2.UnifiedTS)
	}
}

func TestSourceSwitchChainsEpochs(t *testing.T) {
	m, _ := NewMapper(1, scale90k())
	_, _ = m.Begin(100, 0, 0)
	r, err := m.Resolve(100, 900, 0)
	if err != nil {
		t.Fatal(err)
	}
	if r.UnifiedTS != 900 {
		t.Fatalf("first epoch tick = %d", r.UnifiedTS)
	}
	ev, err := m.SwitchSource(200, 50, 777)
	if err != nil {
		t.Fatal(err)
	}
	if ev.FromSSRC != 100 || ev.ToSSRC != 200 || ev.NewEpochIndex != 1 || ev.InputOffset != 777 {
		t.Fatalf("switch event wrong: %+v", ev)
	}
	// New epoch starts at the previous tip. Its first packet raw timestamp
	// maps to exactly the tip, so the shared timeline never rewinds.
	r2, err := m.Resolve(200, 50, 777)
	if err != nil {
		t.Fatal(err)
	}
	if r2.UnifiedTS != 900 {
		t.Fatalf("new epoch anchor tick = %d, want 900", r2.UnifiedTS)
	}
	if r2.Epoch.Index != 1 || r2.Epoch.SourceSSRC != 200 {
		t.Fatal("new epoch fields wrong")
	}
	// A later packet in the new epoch advances from its base by raw delta.
	r3, err := m.Resolve(200, 100, 800)
	if err != nil {
		t.Fatal(err)
	}
	if r3.UnifiedTS != 950 {
		t.Fatalf("new epoch advance tick = %d, want 950", r3.UnifiedTS)
	}
	// Old source is still resolvable for RTCP lookups.
	u, err := m.MapRTCP(100, 900, 800)
	if err != nil || u != 900 {
		t.Fatalf("RTCP lookup of old source: u=%d err=%v", u, err)
	}
}

func TestRTCPMappingFailuresCarryStageAndOffset(t *testing.T) {
	m, _ := NewMapper(1, scale90k())
	_, _ = m.Begin(100, 1000, 0)
	if _, err := m.MapRTCP(4242, 0, 333); err == nil {
		t.Fatal("unknown SSRC must fail")
	} else {
		var se *model.Error
		if !errors.As(err, &se) || se.Stage != model.StageRTCP || se.Offset != 333 {
			t.Fatalf("RTCP mapping error missing stage/offset: %v", err)
		}
	}
	u, err := m.MapRTCP(100, 1090, 400)
	if err != nil || u != 90 {
		t.Fatalf("RTCP map: u=%d err=%v", u, err)
	}
}

func TestRTCPMappingAcrossWrap(t *testing.T) {
	m, _ := NewMapper(1, scale90k())
	_, _ = m.Begin(100, 0xFFFFFFF0, 0)
	_, _ = m.Resolve(100, 8, 0) // one full wrap, expanded == 24
	u, err := m.MapRTCP(100, 8, 10)
	if err != nil {
		t.Fatal(err)
	}
	if u != 24 {
		t.Fatalf("RTCP across wrap = %d, want 24", u)
	}
}

func TestInvalidScaleRejected(t *testing.T) {
	if _, err := NewMapper(1, clock.Rational{Num: 0, Den: 90000}); err == nil {
		t.Fatal("invalid scale must be rejected")
	}
}

func TestDoubleBeginRejected(t *testing.T) {
	m, _ := NewMapper(1, scale90k())
	_, _ = m.Begin(100, 0, 0)
	if _, err := m.Begin(100, 0, 0); err == nil {
		t.Fatal("second Begin must fail")
	}
}
