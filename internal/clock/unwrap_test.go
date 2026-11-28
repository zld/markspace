package clock

import (
	"testing"

	"mediacross/internal/report"
)

func TestUnwrapperForwardWrap(t *testing.T) {
	u, err := NewUnwrapper(1<<32, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	u.Seed(0xFFFFFF00)
	r1, err := u.Repair(0x00000100) // wrapped 0x100 + 0x200 ticks
	if err != nil {
		t.Fatal(err)
	}
	if !r1.Wrapped || r1.Wraps != 1 {
		t.Fatalf("expected one wrap: %+v", r1)
	}
	if r1.Fixed != int64(1<<32)+0x100 {
		t.Fatalf("fixed = %d", r1.Fixed)
	}
	if r1.Raw != 0x100 {
		t.Fatalf("raw provenance lost: %d", r1.Raw)
	}
	r2, err := u.Repair(0x00000300)
	if err != nil {
		t.Fatal(err)
	}
	if r2.Fixed != int64(1<<32)+0x300 || r2.Wraps != 1 {
		t.Fatalf("second sample = %+v", r2)
	}
	if r2.Correction != int64(1<<32) {
		t.Fatalf("correction = %d", r2.Correction)
	}
}

func TestUnwrapperMonotonicNoWrap(t *testing.T) {
	u, _ := NewUnwrapper(1<<32, 9000)
	u.Seed(1000)
	for _, raw := range []uint64{4000, 7000, 10000} {
		r, err := u.Repair(raw)
		if err != nil {
			t.Fatalf("raw %d: %v", raw, err)
		}
		if r.Fixed != int64(raw) || r.Wraps != 0 {
			t.Fatalf("raw %d -> %+v", raw, r)
		}
	}
}

func TestUnwrapperRelativeTolerance(t *testing.T) {
	u, _ := NewUnwrapper(1<<32, 1000)
	u.Seed(5000)
	// 8000 is 3000 ahead: beyond tolerance.
	if _, err := u.Repair(8000); err == nil {
		t.Fatal("expected jump fault")
	} else if report.AsFault(err).Class != report.ClassJumpAmbiguity {
		t.Fatalf("class = %v", report.AsFault(err).Class)
	}
	// 5500 is 500 ahead: allowed, and state must not have advanced on failure.
	r, err := u.Repair(5500)
	if err != nil {
		t.Fatal(err)
	}
	if r.Fixed != 5500 {
		t.Fatalf("fixed = %d", r.Fixed)
	}
}

func TestUnwrapperBackwardJumpIsAmbiguous(t *testing.T) {
	u, _ := NewUnwrapper(1<<32, 1<<20)
	u.Seed(10000)
	_, err := u.Repair(5000)
	if err == nil {
		t.Fatal("backward jump must not be silently accepted")
	}
	if report.AsFault(err).Class != report.ClassJumpAmbiguity {
		t.Fatalf("class = %v", report.AsFault(err).Class)
	}
}

func TestUnwrapperRequiresUniqueConfig(t *testing.T) {
	// Tolerance >= modulus/2 makes wrap vs jump indistinguishable.
	if _, err := NewUnwrapper(1<<16, 1<<15); err == nil {
		t.Fatal("expected ambiguity config rejection")
	} else if report.AsFault(err).Class != report.ClassTimebaseAmbiguity {
		t.Fatalf("class = %v", report.AsFault(err).Class)
	}
	if _, err := NewUnwrapper(1, 0); err == nil {
		t.Fatal("modulus < 2 must fail")
	}
}

func TestUnwrapperRequiresSeed(t *testing.T) {
	u, _ := NewUnwrapper(1<<32, 1000)
	if _, err := u.Repair(42); err == nil {
		t.Fatal("expected no-history fault")
	}
}

func TestSwitchRecordsCorrection(t *testing.T) {
	u, _ := NewUnwrapper(1<<32, 9000)
	u.Seed(1000000)
	last, err := u.Repair(1003000)
	if err != nil {
		t.Fatal(err)
	}
	// Source switch: new source starts at raw 40; continue 3003 ticks later.
	target := last.Fixed + 3003
	sw, err := u.Switch(40, target)
	if err != nil {
		t.Fatal(err)
	}
	if sw.Raw != 40 || sw.Fixed != target {
		t.Fatalf("switch = %+v", sw)
	}
	if sw.Correction != target-40 {
		t.Fatalf("correction = %d, want %d", sw.Correction, target-40)
	}
	if sw.Jump != 3003 {
		t.Fatalf("jump = %d, want 3003", sw.Jump)
	}
	if sw.Previous != last.Fixed {
		t.Fatalf("previous = %d, want %d", sw.Previous, last.Fixed)
	}
	// Subsequent samples continue from the switched origin.
	next, err := u.Repair(340)
	if err != nil {
		t.Fatal(err)
	}
	if next.Fixed != target+300 {
		t.Fatalf("post-switch fixed = %d, want %d", next.Fixed, target+300)
	}
}

func TestSwitchBeforeSeedFails(t *testing.T) {
	u, _ := NewUnwrapper(1<<32, 1000)
	if _, err := u.Switch(1, 2); err == nil {
		t.Fatal("expected switch without seed to fail")
	}
}
