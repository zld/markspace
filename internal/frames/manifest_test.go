package frames

import (
	"strings"
	"testing"

	"rtpregress/internal/clock"
	"rtpregress/internal/fault"
)

func validManifest() *Manifest {
	digest := strings.Repeat("ab", 32)
	return &Manifest{
		Source:   "video.mp4",
		TrackID:  1,
		Timebase: clock.Timebase{Num: 1, Den: 90000},
		Frames: []FrameMeta{
			{Index: 0, Ticks: 0, Offset: 100, Length: 40, SHA256: digest, FragSizes: []uint32{20, 20}},
			{Index: 1, Ticks: 3000, Offset: 140, Length: 30, SHA256: digest, FragSizes: []uint32{30}},
		},
	}
}

func TestValidateOK(t *testing.T) {
	if err := validManifest().Validate(1000); err != nil {
		t.Fatal(err)
	}
}

func TestFrameBeyondFileLocated(t *testing.T) {
	m := validManifest()
	m.Frames[1].Offset = 990 // 990+30 > 1000
	err := m.Validate(1000)
	fe, ok := err.(*fault.Error)
	if !ok || fe.Code != fault.CodeManifest || fe.Offset != 990 {
		t.Fatalf("expected located manifest fault, got %v", err)
	}
}

func TestFragmentSumMismatch(t *testing.T) {
	m := validManifest()
	m.Frames[0].FragSizes = []uint32{10, 10} // sums to 20, length is 40
	err := m.Validate(1000)
	fe, ok := err.(*fault.Error)
	if !ok || fe.Code != fault.CodeFragment || fe.Offset != 100 {
		t.Fatalf("expected fragment fault at frame offset, got %v", err)
	}
}

func TestNonMonotonicTicks(t *testing.T) {
	m := validManifest()
	m.Frames[1].Ticks = 0
	if err := m.Validate(1000); err == nil {
		t.Fatal("non-monotonic ticks must be rejected")
	}
}

func TestBadDigestRejected(t *testing.T) {
	m := validManifest()
	m.Frames[0].SHA256 = "not-hex"
	if err := m.Validate(1000); err == nil {
		t.Fatal("malformed digest must be rejected")
	}
}

func TestManifestDigestStable(t *testing.T) {
	d1, err := validManifest().Digest()
	if err != nil {
		t.Fatal(err)
	}
	d2, _ := validManifest().Digest()
	if d1 != d2 {
		t.Fatal("manifest digest must be deterministic")
	}
}
