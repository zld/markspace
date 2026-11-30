package fixture

import (
	"os"
	"path/filepath"
	"testing"

	"streamcheck/timeline"
)

func TestFrameDurationSegmentSum(t *testing.T) {
	var sum uint32
	for i := 0; i < FramesPerSegment; i++ {
		sum += FrameDuration(i)
	}
	// 30 VFR frames (alternating 2400/3600 ticks) total one 3-second segment.
	if sum != VideoTimeScale*SegmentSeconds {
		t.Fatalf("segment frame durations = %d, want %d", sum, VideoTimeScale*SegmentSeconds)
	}
}

func TestBuildSourceDeterministic(t *testing.T) {
	a := BuildSource(RenditionHigh, 320, 180)
	b := BuildSource(RenditionHigh, 320, 180)
	if FrameHash(a) != FrameHash(b) {
		t.Fatal("frame hash differs across identical builds")
	}
	if len(a.Frames) != FrameCount {
		t.Fatalf("frame count = %d, want %d", len(a.Frames), FrameCount)
	}
	if !a.Frames[0].Keyframe || a.Frames[1].Keyframe {
		t.Fatal("keyframe stride wrong")
	}
	mean := PixelMean(a)
	if mean < 0 || mean > 255 {
		t.Fatalf("pixel mean out of range: %v", mean)
	}
	peak := AudioPeakDBFS(a)
	if peak > 0 {
		t.Fatalf("audio peak above 0 dBFS: %v", peak)
	}
}

func TestWriteFragmentRoundtripShape(t *testing.T) {
	src := BuildSource(RenditionLow, 160, 90)
	frag, err := WriteFragment(VideoTrackID, 1, 0, videoSamples(src, 0), segmentEmsg(0))
	if err != nil {
		t.Fatal(err)
	}
	if string(frag[4:8]) != "styp" {
		t.Fatal("fragment must start with styp")
	}
	if off, _ := locateTopLevel(frag, "emsg"); off < 0 {
		t.Fatal("emsg box missing")
	}
	// Truncation must keep the stream shorter but preserve the moof marker.
	trunc := truncateFirstEmsg(frag)
	if len(trunc) >= len(frag) {
		t.Fatal("truncation did not shrink fragment")
	}
}

func TestGenerateNormalTree(t *testing.T) {
	dir := t.TempDir()
	layout, err := Generate(filepath.Join(dir, "out"), CaseNormal)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range layout.Renditions {
		for _, name := range []string{"video-0.m4s", "audio-0.m4s", "video.rtp", "audio.rtp", "meta.bin"} {
			if _, err := os.Stat(filepath.Join(layout.Dir, r.ID, name)); err != nil {
				t.Fatalf("missing %s/%s: %v", r.ID, name, err)
			}
		}
	}
	st := layout.Stats()
	if st.FrameHash == "" || st.SegmentHash == "" {
		t.Fatal("stats hashes empty")
	}
	var _ timeline.Rate = timeline.CommonTimeBase
}

func TestGenerateDamagedAndFatal(t *testing.T) {
	for _, c := range []string{CaseDamaged, CaseFatal} {
		dir := t.TempDir()
		if _, err := Generate(filepath.Join(dir, c), c); err != nil {
			t.Fatalf("case %s: %v", c, err)
		}
	}
	if _, err := Generate(t.TempDir(), "nope"); err == nil {
		t.Fatal("expected unknown case error")
	}
}
