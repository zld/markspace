package fixture

import (
	"context"
	"os"
	"os/exec"
	"testing"

	"media-check/internal/codec"
	"media-check/internal/fault"
)

func skipIfNoFFmpeg(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
}

func TestParseCodecs(t *testing.T) {
	got, err := ParseCodecs("h264, av1,h264")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != H264 || got[1] != AV1 {
		t.Fatalf("got %v", got)
	}
	if _, err := ParseCodecs("vp9"); err == nil {
		t.Fatal("expected error for vp9")
	}
	if _, err := ParseCodecs(","); err == nil {
		t.Fatal("expected error for empty list")
	}
}

func TestGenerateAllCodecs(t *testing.T) {
	skipIfNoFFmpeg(t)
	dir := t.TempDir()
	set, err := Generate(context.Background(), Config{Dir: dir}, 37, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Sources) != 3 {
		t.Fatalf("sources=%d", len(set.Sources))
	}
	for _, c := range AllCodecs() {
		src, ok := set.Sources[c]
		if !ok {
			t.Fatalf("missing %s", c)
		}
		raw, err := os.ReadFile(src.Raw)
		if err != nil {
			t.Fatal(err)
		}
		kind := codec.H264
		switch c {
		case H265:
			kind = codec.H265
		case AV1:
			kind = codec.AV1
		}
		st, err := codec.Parse(raw, kind, codec.Limit{})
		if err != nil {
			t.Fatalf("%s raw does not parse: %v", c, err)
		}
		if len(st.Keyframes()) == 0 {
			t.Fatalf("%s has no keyframes", c)
		}
		// The corrupt copy differs from the raw copy at exactly one byte.
		corrupt, err := os.ReadFile(src.Corrupt)
		if err != nil {
			t.Fatal(err)
		}
		if len(corrupt) != len(raw) {
			t.Fatalf("%s corrupt copy changed length", c)
		}
		diffs := 0
		var at int64
		for i := range raw {
			if raw[i] != corrupt[i] {
				diffs++
				at = int64(i)
			}
		}
		if diffs != 1 || at != 37 {
			t.Fatalf("%s corrupt diffs=%d at=%d", c, diffs, at)
		}
		if _, err := os.Stat(src.MP4); err != nil {
			t.Fatalf("%s mp4 missing: %v", c, err)
		}
	}
}

func TestCorruptOffsetBeyondFile(t *testing.T) {
	skipIfNoFFmpeg(t)
	dir := t.TempDir()
	_, err := Generate(context.Background(), Config{Dir: dir, Codecs: []Codec{H264}}, 1<<30, nil)
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeUsage {
		t.Fatalf("err=%v", err)
	}
}

func TestExpectedFrames(t *testing.T) {
	c := Config{Rate: 10, Seconds: 1}
	if c.ExpectedFrames() != 10 {
		t.Fatalf("frames=%d", c.ExpectedFrames())
	}
}
