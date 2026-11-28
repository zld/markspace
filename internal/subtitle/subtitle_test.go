package subtitle

import (
	"strings"
	"testing"

	"archivectl/internal/clock"
)

const sampleSRT = "1\r\n00:00:01,000 --> 00:00:03,500\r\nHello\r\nWorld\r\n\r\n2\r\n00:00:04,000 --> 00:00:05,000\r\nSecond cue\r\n"

func TestParseSRTMultiLineAndOffsets(t *testing.T) {
	res := ParseSRT([]byte(sampleSRT))
	if len(res.Cues) != 2 {
		t.Fatalf("cues=%d issues=%v", len(res.Cues), res.Issues)
	}
	c := res.Cues[0]
	if c.Start != clock.Second || c.End != 3*clock.Second+500_000_000 {
		t.Fatalf("times start=%d end=%d", c.Start, c.End)
	}
	if c.TextJoined() != "Hello\nWorld" {
		t.Fatalf("text=%q", c.TextJoined())
	}
	if c.Offset != 0 || c.Line != 1 {
		t.Fatalf("offset=%d line=%d", c.Offset, c.Line)
	}
	if c.SpanEnd != int64(strings.Index(sampleSRT, "2\r\n00:00:04"))-2 {
		t.Fatalf("spanEnd=%d", c.SpanEnd)
	}
	if res.Cues[1].Offset != int64(strings.Index(sampleSRT, "2\r\n00:00:04")) {
		t.Fatalf("second offset=%d", res.Cues[1].Offset)
	}
	if !res.Complete {
		t.Fatalf("expected complete result, issues=%v", res.Issues)
	}
}

func TestParseSRTBadTimingKeepsOffsetAndContinues(t *testing.T) {
	in := "1\n00:00:01,000 --> 00:00:02,000\nok\n\n2\n00:0X:01,000 --> 00:00:02,000\nbad\n\n3\n00:00:05,000 --> 00:00:06,000\nlast\n"
	res := ParseSRT([]byte(in))
	if len(res.Cues) != 2 {
		t.Fatalf("cues=%d want 2", len(res.Cues))
	}
	if len(res.Issues) != 1 {
		t.Fatalf("issues=%v", res.Issues)
	}
	is := res.Issues[0]
	wantOffset := int64(strings.Index(in, "00:0X"))
	if is.Offset != wantOffset {
		t.Fatalf("offset=%d want %d", is.Offset, wantOffset)
	}
	if is.Line != 6 {
		t.Fatalf("line=%d want 6", is.Line)
	}
	if res.Cues[1].TextJoined() != "last" {
		t.Fatalf("did not continue scanning: %q", res.Cues[1].TextJoined())
	}
}

func TestParseSRTTruncatedCue(t *testing.T) {
	in := "1\n00:00:01,000 --> 00:00:02,000\nok\n\n2\n00:00:03,000 --> 00:00:04,000"
	res := ParseSRT([]byte(in))
	if len(res.Cues) != 1 {
		t.Fatalf("cues=%d", len(res.Cues))
	}
	if res.Complete {
		t.Fatal("truncated file should not be complete")
	}
	if len(res.Issues) != 1 || res.Issues[0].Code != clock.CodeTruncated {
		t.Fatalf("issues=%v", res.Issues)
	}
	if res.Issues[0].Offset != int64(strings.Index(in, "2\n00:00:03")) {
		t.Fatalf("truncated offset=%d", res.Issues[0].Offset)
	}
}

func TestParseSRTReversedRange(t *testing.T) {
	in := "1\n00:00:05,000 --> 00:00:02,000\nbad\n\n2\n00:00:06,000 --> 00:00:07,000\ngood\n"
	res := ParseSRT([]byte(in))
	if len(res.Cues) != 1 || res.Cues[0].TextJoined() != "good" {
		t.Fatalf("cues=%v", res.Cues)
	}
	if len(res.Issues) != 1 || res.Issues[0].Code != clock.CodeCueRange {
		t.Fatalf("issues=%v", res.Issues)
	}
}

const sampleVTT = "WEBVTT - sample\nKind: captions\n\nNOTE this is a note\nspanning lines\n\nintro\n00:00.000 --> 00:02.500 align:start position:10%\nHello\nVTT\n\n00:03.000 --> 00:04.000 line:0\nPlain\n"

func TestParseVTTIdentifiersSettingsNotes(t *testing.T) {
	res := ParseVTT([]byte(sampleVTT))
	if len(res.Cues) != 2 {
		t.Fatalf("cues=%d issues=%v", len(res.Cues), res.Issues)
	}
	c := res.Cues[0]
	if c.ID != "intro" {
		t.Fatalf("id=%q", c.ID)
	}
	if c.Start != 0 || c.End != 2_500_000_000 {
		t.Fatalf("times %d %d", c.Start, c.End)
	}
	if c.Settings != "align:start position:10%" {
		t.Fatalf("settings=%q", c.Settings)
	}
	if c.TextJoined() != "Hello\nVTT" {
		t.Fatalf("text=%q", c.TextJoined())
	}
	if res.Cues[1].Settings != "line:0" || res.Cues[1].ID != "" {
		t.Fatalf("second cue id=%q settings=%q", res.Cues[1].ID, res.Cues[1].Settings)
	}
}

func TestParseVTTMissingSignature(t *testing.T) {
	res := ParseVTT([]byte("00:00.000 --> 00:01.000\nhi\n"))
	if len(res.Issues) == 0 || res.Issues[0].Code != clock.CodeSubtitle {
		t.Fatalf("issues=%v", res.Issues)
	}
	if res.Complete {
		t.Fatal("missing signature should mark incomplete")
	}
}

func TestParseVTTBadTimestampOffset(t *testing.T) {
	in := "WEBVTT\n\n00:00.000 --> 00:01.000\nok\n\n00:99.000 --> 00:02.000\nbad\n\n00:03.000 --> 00:04.000\nlast\n"
	res := ParseVTT([]byte(in))
	if len(res.Cues) != 2 {
		t.Fatalf("cues=%d", len(res.Cues))
	}
	if len(res.Issues) != 1 {
		t.Fatalf("issues=%v", res.Issues)
	}
	is := res.Issues[0]
	if is.Code != clock.CodeFieldRange {
		t.Fatalf("code=%s", is.Code)
	}
	want := int64(strings.Index(in, "00:99"))
	if is.Offset != want {
		t.Fatalf("offset=%d want %d", is.Offset, want)
	}
}

func TestVTTTimestampShapes(t *testing.T) {
	ns, err := ParseVTTTimestamp("02:03.004", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if ns != (2*60+3)*clock.Second+4_000_000 {
		t.Fatalf("ns=%d", ns)
	}
	ns, err = ParseVTTTimestamp("01:02:03.004", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if ns != (3600+2*60+3)*clock.Second+4_000_000 {
		t.Fatalf("ns=%d", ns)
	}
	if _, err := ParseVTTTimestamp("00:00.1", 0, 1); clock.CodeOf(err) != clock.CodeBadTimecode {
		t.Fatalf("short fraction code=%s", clock.CodeOf(err))
	}
}

func TestDetectFormat(t *testing.T) {
	if DetectFormat([]byte("\uFEFFWEBVTT\n")) != VTT {
		t.Fatal("BOM VTT not detected")
	}
	if DetectFormat([]byte("1\n00:00:01,000 --> 00:00:02,000\nhi\n")) != SRT {
		t.Fatal("SRT not detected")
	}
}

func TestCheckBounds(t *testing.T) {
	cues := []Cue{{Index: 1, Start: 0, End: 5 * clock.Second}, {Index: 2, Start: 9 * clock.Second, End: 12 * clock.Second}}
	issues := CheckBounds(cues, 10*clock.Second)
	if len(issues) != 1 || issues[0].CueIndex != 2 {
		t.Fatalf("issues=%v", issues)
	}
	if issues[0].Code != clock.CodeCueOutOfRange {
		t.Fatalf("code=%s", issues[0].Code)
	}
}
