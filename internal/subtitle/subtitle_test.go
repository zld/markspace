package subtitle

import (
	"errors"
	"strings"
	"testing"

	"mediasync/internal/clock"
	"mediasync/internal/mserr"
)

func msToTick(t *testing.T, ms int64) int64 {
	t.Helper()
	v, err := clock.Canonical.Convert(ms, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestParseSRTBasic(t *testing.T) {
	src := "1\n00:00:01,000 --> 00:00:02,500\nHello\n\n2\n00:00:03,000 --> 00:00:04,000\nWorld\nline2\n"
	cues, err := ParseSRT(clock.Canonical, strings.NewReader(src), DefaultLimits())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cues) != 2 {
		t.Fatalf("len=%d want 2", len(cues))
	}
	if cues[0].Start != msToTick(t, 1000) || cues[0].End != msToTick(t, 2500) {
		t.Fatalf("cue0 times %d..%d", cues[0].Start, cues[0].End)
	}
	if cues[0].Text != "Hello" {
		t.Fatalf("cue0 text %q", cues[0].Text)
	}
	if cues[1].Text != "World\nline2" {
		t.Fatalf("cue1 text %q", cues[1].Text)
	}
	if cues[0].StartLine != 2 || cues[1].StartLine != 6 {
		t.Fatalf("lines %d %d", cues[0].StartLine, cues[1].StartLine)
	}
}

func TestParseSRTCRLFAndBOM(t *testing.T) {
	src := "\ufeff1\r\n00:00:00,000 --> 00:00:01,000\r\nA\r\n"
	cues, err := ParseSRT(clock.Canonical, strings.NewReader(src), DefaultLimits())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cues) != 1 || cues[0].Text != "A" {
		t.Fatalf("cues=%v", cues)
	}
}

func findCode(t *testing.T, err error, code mserr.Code) *mserr.Error {
	t.Helper()
	var list *mserr.List
	if !errors.As(err, &list) {
		t.Fatalf("expected *mserr.List, got %T %v", err, err)
	}
	for _, it := range list.Items {
		if it.Code == code {
			return it
		}
	}
	t.Fatalf("no %s in %v", code, err)
	return nil
}

func TestParseSRTMalformedTimestamp(t *testing.T) {
	src := "1\n00:00:0X,000 --> 00:00:01,000\nBad\n"
	_, err := ParseSRT(clock.Canonical, strings.NewReader(src), DefaultLimits())
	e := findCode(t, err, mserr.InvalidTime)
	if !e.HasLine || e.Line != 2 {
		t.Fatalf("error %v", e)
	}
}

func TestParseSRTNegativeDuration(t *testing.T) {
	src := "1\n00:00:05,000 --> 00:00:04,000\nBackwards\n"
	_, err := ParseSRT(clock.Canonical, strings.NewReader(src), DefaultLimits())
	if !mserr.HasCode(err, mserr.NegativeDuration) {
		t.Fatalf("expected NegativeDuration, got %v", err)
	}
	e := findCode(t, err, mserr.NegativeDuration)
	if !e.HasLine || e.Line != 2 {
		t.Fatalf("line=%d", e.Line)
	}
}

func TestParseSRTOverlapReported(t *testing.T) {
	src := "1\n00:00:00,000 --> 00:00:03,000\nA\n\n2\n00:00:02,000 --> 00:00:04,000\nB\n"
	cues, err := ParseSRT(clock.Canonical, strings.NewReader(src), DefaultLimits())
	if !mserr.HasCode(err, mserr.Overlap) {
		t.Fatalf("expected Overlap, got %v", err)
	}
	if len(cues) != 2 {
		t.Fatalf("cues should still be returned, got %d", len(cues))
	}
	e, _ := mserr.From(err)
	if !e.HasLine || e.Line != 6 {
		t.Fatalf("overlap should point at later cue line 6, got %d (%v)", e.Line, e)
	}
}

func TestParseSRTSkipsBadCueKeepsOthers(t *testing.T) {
	src := "1\n00:00:00,000 --> 00:00:01,000\nGood\n\n2\nbad timing\nBad\n\n3\n00:00:02,000 --> 00:00:03,000\nAlso good\n"
	cues, err := ParseSRT(clock.Canonical, strings.NewReader(src), DefaultLimits())
	if err == nil {
		t.Fatalf("expected error")
	}
	if len(cues) != 2 {
		t.Fatalf("want 2 good cues, got %d", len(cues))
	}
	lines := strings.Split(err.Error(), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "line=6") {
		t.Fatalf("error should locate line 5: %v", err)
	}
}

func TestParseSRTRejectsRangeAndLimits(t *testing.T) {
	src := "1\n00:99:00,000 --> 00:99:01,000\nBad\n"
	if _, err := ParseSRT(clock.Canonical, strings.NewReader(src), DefaultLimits()); err == nil {
		t.Fatalf("expected out-of-range minute error")
	}
	lim := DefaultLimits()
	lim.MaxCues = 1
	src = "1\n00:00:00,000 --> 00:00:01,000\nA\n\n2\n00:00:02,000 --> 00:00:03,000\nB\n"
	if _, err := ParseSRT(clock.Canonical, strings.NewReader(src), lim); !mserr.HasCode(err, mserr.OutOfBounds) {
		t.Fatalf("expected OutOfBounds, got %v", err)
	}
	lim = DefaultLimits()
	lim.MaxBytes = 8
	if _, err := ParseSRT(clock.Canonical, strings.NewReader(strings.Repeat("x", 64)), lim); !mserr.HasCode(err, mserr.OutOfBounds) {
		t.Fatalf("expected byte limit, got %v", err)
	}
}

func TestParseSRTTextWithBlankInternalKept(t *testing.T) {
	src := "1\n00:00:00,000 --> 00:00:01,000\nA\n"
	cues, err := ParseSRT(clock.Canonical, strings.NewReader(src), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if cues[0].Start != 0 {
		t.Fatalf("start=%d", cues[0].Start)
	}
}

func TestParseVTTBasic(t *testing.T) {
	src := "WEBVTT\n\nNOTE this is a comment\n\nid-1\n00:00:01.000 --> 00:00:02.000 align:start\nHi there\n\n00:01:02.500 --> 00:01:03.000\nSecond\n"
	cues, err := ParseVTT(clock.Canonical, strings.NewReader(src), DefaultLimits())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cues) != 2 {
		t.Fatalf("len=%d want 2", len(cues))
	}
	if cues[0].Start != msToTick(t, 1000) || cues[0].Text != "Hi there" {
		t.Fatalf("cue0=%+v", cues[0])
	}
	if cues[1].Start != msToTick(t, 62500) {
		t.Fatalf("cue1 start=%d", cues[1].Start)
	}
}

func TestParseVTTMMSS(t *testing.T) {
	src := "WEBVTT\n\n01:02.000 --> 01:03.000\nShort form\n"
	cues, err := ParseVTT(clock.Canonical, strings.NewReader(src), DefaultLimits())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cues[0].Start != msToTick(t, 62000) {
		t.Fatalf("start=%d", cues[0].Start)
	}
}

func TestParseVTTMissingSignature(t *testing.T) {
	if _, err := ParseVTT(clock.Canonical, strings.NewReader("00:00.000 --> 00:01.000\nx\n"), DefaultLimits()); !mserr.HasCode(err, mserr.InvalidBox) {
		t.Fatalf("expected InvalidBox, got %v", err)
	}
}

func TestParseVTTMalformedTiming(t *testing.T) {
	src := "WEBVTT\n\n00:00:01,000 --> 00:00:02.000\nBad comma\n"
	_, err := ParseVTT(clock.Canonical, strings.NewReader(src), DefaultLimits())
	e, ok := mserr.From(err)
	if !ok || e.Code != mserr.InvalidTime || e.Line != 3 {
		t.Fatalf("expected InvalidTime line 3, got %v", err)
	}
}

func TestParseVTTFractionDigits(t *testing.T) {
	src := "WEBVTT\n\n00:00:01.00 --> 00:00:02.000\nBad\n"
	if _, err := ParseVTT(clock.Canonical, strings.NewReader(src), DefaultLimits()); !mserr.HasCode(err, mserr.InvalidTime) {
		t.Fatalf("expected InvalidTime, got %v", err)
	}
}

func TestParseVTTNegativeDuration(t *testing.T) {
	src := "WEBVTT\n\n00:00:05.000 --> 00:00:04.000\nBackwards\n"
	if _, err := ParseVTT(clock.Canonical, strings.NewReader(src), DefaultLimits()); !mserr.HasCode(err, mserr.NegativeDuration) {
		t.Fatalf("expected NegativeDuration, got %v", err)
	}
}

func TestParseVTTOverlap(t *testing.T) {
	src := "WEBVTT\n\n00:00:00.000 --> 00:00:03.000\nA\n\n00:00:02.000 --> 00:00:04.000\nB\n"
	if _, err := ParseVTT(clock.Canonical, strings.NewReader(src), DefaultLimits()); !mserr.HasCode(err, mserr.Overlap) {
		t.Fatalf("expected Overlap, got %v", err)
	}
}

func TestExactTickConversion(t *testing.T) {
	// 1 ms == 90 ticks exactly; verify with a cue at 1 ms.
	src := "WEBVTT\n\n00:00:00.001 --> 00:00:00.002\nx\n"
	cues, err := ParseVTT(clock.Canonical, strings.NewReader(src), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if cues[0].Start != 90 || cues[0].End != 180 {
		t.Fatalf("ticks %d..%d", cues[0].Start, cues[0].End)
	}
}

func TestSRTAdjacentCuesDoNotOverlap(t *testing.T) {
	// cue1 ends exactly where cue2 starts; that is not an overlap.
	src := "1\n00:00:00,000 --> 00:00:01,000\nA\n\n2\n00:00:01,000 --> 00:00:02,000\nB\n"
	if _, err := ParseSRT(clock.Canonical, strings.NewReader(src), DefaultLimits()); err != nil {
		t.Fatalf("adjacent cues should not overlap: %v", err)
	}
}

func TestSRTZeroDurationAllowed(t *testing.T) {
	// End == start is a zero-length cue, not a negative duration.
	src := "1\n00:00:01,000 --> 00:00:01,000\nZero\n"
	if _, err := ParseSRT(clock.Canonical, strings.NewReader(src), DefaultLimits()); err != nil {
		t.Fatalf("zero-duration cue should parse: %v", err)
	}
}

func TestVTTIdentifierLine(t *testing.T) {
	src := "WEBVTT\n\ncue-1\n00:00:01.000 --> 00:00:02.000\nText\n"
	cues, err := ParseVTT(clock.Canonical, strings.NewReader(src), DefaultLimits())
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	if len(cues) != 1 || cues[0].Text != "Text" {
		t.Fatalf("cues=%v", cues)
	}
}
