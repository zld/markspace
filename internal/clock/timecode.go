package clock

import (
	"fmt"
	"strconv"
	"strings"

	"mediasync/internal/mserr"
)

// Mode distinguishes drop-frame from non-drop-frame counting for the 29.97
// family. Only 29.97 supports drop-frame; the 24, 25, 30, 50 and 60 rates are
// always non-drop-frame.
type Mode uint8

const (
	// NDF is non-drop-frame counting.
	NDF Mode = iota
	// DF is SMPTE drop-frame counting, defined only for 29.97.
	DF
)

// Timecode is a parsed SMPTE-style timecode at a fixed frame rate.
type Timecode struct {
	Hours   int
	Minutes int
	Seconds int
	Frames  int
	Rate    Rate
	Mode    Mode
}

// ParseRate maps a user-facing rate token onto an exact Rate. Supported:
// 24, 25, 29.97, 29.97df, 30, 50, 60. Case and surrounding space are ignored.
// The "df" suffix is only meaningful and accepted for 29.97.
func ParseRate(s string) (Rate, Mode, error) {
	t := strings.ToLower(strings.TrimSpace(s))
	mode := NDF
	if strings.HasSuffix(t, "df") {
		mode = DF
		t = strings.TrimSpace(strings.TrimSuffix(t, "df"))
	}
	var rate Rate
	switch t {
	case "23.976", "24000/1001":
		rate = Rate23976
	case "24":
		rate = Rate24
	case "25":
		rate = Rate25
	case "29.97", "30/1.001", "30000/1001":
		rate = Rate2997
	case "30":
		rate = Rate30
	case "50":
		rate = Rate50
	case "60":
		rate = Rate60
	default:
		return Rate{}, NDF, mserr.New(mserr.UnsupportedRate, "timecode.parse_rate", "unsupported frame rate %q", s)
	}
	if mode == DF && rate != Rate2997 {
		return Rate{}, NDF, mserr.New(mserr.UnsupportedRate, "timecode.parse_rate", "drop-frame counting is undefined for %q", s)
	}
	return rate, mode, nil
}

// frameCount returns the integer frame index the timecode labels, without
// drop-frame adjustment. Callers apply the drop-frame rule first.
func (tc Timecode) frameCount() (int64, error) {
	if tc.Hours < 0 || tc.Minutes < 0 || tc.Seconds < 0 || tc.Frames < 0 {
		return 0, mserr.New(mserr.InvalidTime, "timecode.frames", "negative timecode field")
	}
	if tc.Minutes >= 60 || tc.Seconds >= 60 {
		return 0, mserr.New(mserr.InvalidTime, "timecode.frames", "minutes/seconds out of range %02d:%02d", tc.Minutes, tc.Seconds)
	}
	nominal := tc.Rate.nominalFPS()
	if int64(tc.Frames) >= nominal {
		return 0, mserr.New(mserr.InvalidTime, "timecode.frames", "frame %d out of range for nominal rate %d", tc.Frames, nominal)
	}
	// Frames in a nominal second/hour counted as if the rate were integral.
	fps := nominal
	total := int64(tc.Hours)*3600*fps + int64(tc.Minutes)*60*fps + int64(tc.Seconds)*fps + int64(tc.Frames)
	return total, nil
}

// nominalFPS returns the integer frame-rate used to label drop-frame
// timecodes (30 for 29.97, 24 for 23.976).
func (r Rate) nominalFPS() int64 {
	if r.Num >= r.Den*2 {
		// Round Num/Den to nearest integer for the labelling rate.
		return (r.Num + r.Den/2) / r.Den
	}
	return r.Num / r.Den
}

// dropFrames returns how many labels are skipped per drop minute (2 for
// 29.97) and confirms the rate supports drop-frame.
func (r Rate) dropFrames() (int64, error) {
	if r != Rate2997 {
		return 0, mserr.New(mserr.UnsupportedRate, "timecode.drop", "drop-frame counting requires 29.97 fps, got %s", r.String())
	}
	return 2, nil
}

// Ticks converts the timecode to canonical ticks at tb, applying drop-frame
// renumbering when Mode is DF and rejecting skipped labels.
func (tc Timecode) Ticks(tb Timebase) (int64, error) {
	if err := tb.Validate(); err != nil {
		return 0, err
	}
	if err := tc.Rate.Validate(); err != nil {
		return 0, err
	}
	nominal := tc.Rate.nominalFPS()
	if tc.Minutes >= 60 || tc.Seconds >= 60 {
		return 0, mserr.New(mserr.InvalidTime, "timecode.ticks", "minutes/seconds out of range %02d:%02d", tc.Minutes, tc.Seconds)
	}
	if int64(tc.Frames) >= nominal {
		return 0, mserr.New(mserr.InvalidTime, "timecode.ticks", "frame %d out of range for %d fps labelling", tc.Frames, nominal)
	}
	if tc.Mode == DF {
		drop, err := tc.Rate.dropFrames()
		if err != nil {
			return 0, err
		}
		// Drop-frame labels 00 and 01 do not exist at the start of every
		// minute except minute 0 of each hour.
		if tc.Seconds == 0 && tc.Frames < int(drop) && tc.Minutes%10 != 0 {
			return 0, mserr.New(mserr.DropFrameSkip, "timecode.ticks",
				"drop-frame label %02d:%02d:%02d:%02d does not exist", tc.Hours, tc.Minutes, tc.Seconds, tc.Frames)
		}
	}
	frames, err := tc.frameCount()
	if err != nil {
		return 0, err
	}
	if tc.Mode == DF {
		drop, _ := tc.Rate.dropFrames()
		totalMinutes := int64(tc.Hours)*60 + int64(tc.Minutes)
		frames -= drop * (totalMinutes - totalMinutes/10)
	}
	if frames < 0 {
		return 0, mserr.New(mserr.InvalidTime, "timecode.ticks", "negative frame count after drop adjustment")
	}
	return tb.FrameTick(frames, tc.Rate)
}

// ParseTimecode parses "HH:MM:SS:FF" (or "HH:MM:SS;FF" for drop-frame) and
// returns canonical ticks. The separator before frames may be ':' (NDF) or
// ';' (DF); a ';' selects drop-frame for 29.97 and is rejected for other
// rates. The literal "29.97df" style rate tokens are handled by ParseRate.
func ParseTimecode(tb Timebase, s string) (int64, Timecode, error) {
	tc, err := parseTimecodeFields(s)
	if err != nil {
		return 0, Timecode{}, err
	}
	ticks, err := tc.Ticks(tb)
	if err != nil {
		return 0, tc, err
	}
	return ticks, tc, nil
}

func parseTimecodeFields(s string) (Timecode, error) {
	trimmed := strings.TrimSpace(s)
	// Shape: HH:MM:SS:FF for NDF, or HH:MM:SS;FF for drop-frame. Exactly
	// three separators; only the last may be ';'.
	if len(trimmed) < 11 {
		return Timecode{}, mserr.New(mserr.InvalidTime, "timecode.parse", "timecode %q is too short", s)
	}
	seps := []byte{trimmed[2], trimmed[5], trimmed[8]}
	if trimmed[2] != ':' || trimmed[5] != ':' || (trimmed[8] != ':' && trimmed[8] != ';') {
		return Timecode{}, mserr.New(mserr.InvalidTime, "timecode.parse", "timecode %q must look like HH:MM:SS:FF or HH:MM:SS;FF", s)
	}
	mode := NDF
	if seps[2] == ';' {
		mode = DF
	}
	fields := []string{trimmed[0:2], trimmed[3:5], trimmed[6:8], trimmed[9:]}
	vals := make([]int, 4)
	for i, p := range fields {
		if p == "" || strings.Trim(p, "0123456789") != "" {
			return Timecode{}, mserr.New(mserr.InvalidTime, "timecode.parse", "invalid field %q in %q", p, s)
		}
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 {
			return Timecode{}, mserr.New(mserr.InvalidTime, "timecode.parse", "invalid field %q in %q", p, s)
		}
		vals[i] = v
	}
	rate := Rate30
	if mode == DF {
		rate = Rate2997
	}
	return Timecode{Hours: vals[0], Minutes: vals[1], Seconds: vals[2], Frames: vals[3], Rate: rate, Mode: mode}, nil
}

// String renders a timecode in its canonical form.
func (tc Timecode) String() string {
	sep := ':'
	if tc.Mode == DF {
		sep = ';'
	}
	return fmt.Sprintf("%02d:%02d:%02d%c%02d", tc.Hours, tc.Minutes, tc.Seconds, sep, tc.Frames)
}
