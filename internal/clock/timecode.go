// Package clock provides the single rational time base shared by every
// subsystem in archivectl. All internal durations are int64 nanoseconds;
// frame-accurate conversions go through exact rational arithmetic so that
// 24, 25, 29.97 DF/NDF and 50 fps stay lossless and deterministic.
package clock

import (
	"fmt"
	"math"
	"math/bits"
	"strconv"
	"strings"
)

// Second is one second in nanoseconds.
const Second int64 = 1_000_000_000

// Rate is a rational frame rate expressed as Num/Den frames per second.
// 29.97 is represented as 30000/1001, never as a rounded float.
type Rate struct {
	Num int64
	Den int64
}

// Common broadcast rates. DF and NDF share the same real-time rate; they
// differ only in how timecode labels are counted.
var (
	Rate24   = Rate{24, 1}
	Rate25   = Rate{25, 1}
	Rate2997 = Rate{30000, 1001}
	Rate50   = Rate{50, 1}
)

// String renders the rate in its canonical broadcast spelling.
func (r Rate) String() string {
	if r.Num == 30000 && r.Den == 1001 {
		return "29.97"
	}
	if r.Den == 1 {
		return strconv.FormatInt(r.Num, 10)
	}
	return fmt.Sprintf("%d/%d", r.Num, r.Den)
}

// Valid reports whether the rate can be used for time base arithmetic.
func (r Rate) Valid() bool {
	return r.Num > 0 && r.Den > 0
}

// NewRate constructs a rate reduced to lowest terms. Reduction keeps
// products in Int64 range for otherwise-equivalent large representations.
func NewRate(num, den int64) (Rate, error) {
	if num <= 0 || den <= 0 {
		return Rate{}, New(CodeBadRate, ErrBadRate, fmt.Sprintf("%d/%d", num, den))
	}
	g := gcd64(num, den)
	return Rate{Num: num / g, Den: den / g}, nil
}

func gcd64(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	if a < 0 {
		return -a
	}
	return a
}

// nominalFPS is the integer frame count used by timecode labels.
func (r Rate) nominalFPS() int64 {
	return divRound(r.Num, r.Den)
}

// FrameDuration returns the rounded duration of a single frame in
// nanoseconds. Use FrameToNanos for absolute timestamps.
func (r Rate) FrameDuration() int64 {
	if !r.Valid() {
		return 0
	}
	return divRound(r.Den*Second, r.Num)
}

// FrameToNanos converts a frame index to an absolute nanosecond timestamp.
func (r Rate) FrameToNanos(frame int64) (int64, error) {
	if !r.Valid() {
		return 0, New(CodeBadRate, ErrBadRate, fmt.Sprintf("invalid rate %d/%d", r.Num, r.Den))
	}
	if frame < 0 {
		return 0, New(CodeNegative, ErrNegative, fmt.Sprintf("frame %d", frame))
	}
	hi, lo := bits.Mul64(uint64(frame), uint64(r.Den)*uint64(Second))
	if hi >= uint64(r.Num) {
		return 0, New(CodeOverflow, ErrOverflow, "frame index too large")
	}
	q, rem := bits.Div64(hi, lo, uint64(r.Num))
	// Round half away from zero; frame is non-negative here.
	if rem*2 >= uint64(r.Num) {
		q++
	}
	if q > math.MaxInt64 {
		return 0, New(CodeOverflow, ErrOverflow, "timestamp too large")
	}
	return int64(q), nil
}

// NanosToFrame converts a nanosecond timestamp to the nearest frame index.
// Nearest-frame mapping is used so FrameToNanos/NanosToFrame round-trip even
// when the frame duration is not an integral number of nanoseconds.
func (r Rate) NanosToFrame(nanos int64) (int64, error) {
	if !r.Valid() {
		return 0, New(CodeBadRate, ErrBadRate, fmt.Sprintf("invalid rate %d/%d", r.Num, r.Den))
	}
	if nanos < 0 {
		return 0, New(CodeNegative, ErrNegative, fmt.Sprintf("nanos %d", nanos))
	}
	// Compute nanos*Num/(Second*Den) exactly using 128-bit intermediates so
	// large or unreduced rates cannot overflow.
	den := uint64(Second) * uint64(r.Den)
	hi, lo := bits.Mul64(uint64(nanos), uint64(r.Num))
	if hi >= den {
		return 0, New(CodeOverflow, ErrOverflow, "timestamp too large for rate")
	}
	q, rem := bits.Div64(hi, lo, den)
	// Round half away from zero, matching FrameToNanos.
	if rem >= den/2+den%2 {
		q++
	}
	if q > math.MaxInt64 {
		return 0, New(CodeOverflow, ErrOverflow, "frame index too large")
	}
	return int64(q), nil
}

// divRound performs round-half-away-from-zero division and reports whether
// the exact result was representable.
func divRound(n, d int64) int64 {
	if d == 0 {
		return 0
	}
	if d < 0 {
		n, d = -n, -d
	}
	if n >= 0 {
		return (n + d/2) / d
	}
	return -((-n + d/2) / d)
}

// divFloor performs floor division.
func divFloor(n, d int64) int64 {
	if d == 0 {
		return 0
	}
	q := n / d
	if (n%d != 0) && ((n < 0) != (d < 0)) {
		q--
	}
	return q
}

// FromComponents builds a nanosecond timestamp from wall-clock components.
func FromComponents(h, m, s, millis int64) (int64, error) {
	if h < 0 || m < 0 || s < 0 || millis < 0 {
		return 0, New(CodeNegative, ErrNegative, "negative clock component")
	}
	if m >= 60 || s >= 60 || millis >= 1000 {
		return 0, New(CodeFieldRange, ErrFieldRange,
			fmt.Sprintf("clock component out of range: %d:%02d:%02d.%03d", h, m, s, millis))
	}
	// Keep an explicit overflow guard for hostile inputs.
	seconds := h
	if seconds > math.MaxInt64/3600 {
		return 0, New(CodeOverflow, ErrOverflow, "hour component too large")
	}
	seconds *= 3600
	seconds += m*60 + s
	if seconds > math.MaxInt64/Second {
		return 0, New(CodeOverflow, ErrOverflow, "timestamp too large")
	}
	return seconds*Second + millis*int64(1_000_000), nil
}

// NDFToFrames converts non-drop-frame timecode components to a frame count.
func NDFToFrames(h, m, s, f int64, r Rate) int64 {
	return (h*3600+m*60+s)*r.nominalFPS() + f
}

// ValidateNDF checks field ranges for a non-drop-frame timecode.
func ValidateNDF(h, m, s, f int64, r Rate) error {
	if !r.Valid() {
		return New(CodeBadRate, ErrBadRate, r.String())
	}
	if h < 0 || m < 0 || s < 0 || f < 0 {
		return New(CodeNegative, ErrNegative, "negative timecode field")
	}
	if m >= 60 || s >= 60 {
		return New(CodeFieldRange, ErrFieldRange, "minute/second out of range")
	}
	if f >= r.nominalFPS() {
		return New(CodeFieldRange, ErrFieldRange,
			fmt.Sprintf("frame %d >= rate %d", f, r.nominalFPS()))
	}
	if h >= 24 {
		return New(CodeFieldRange, ErrFieldRange, fmt.Sprintf("hour %d >= 24", h))
	}
	return nil
}

// ParseRate parses the accepted rate spellings: "24", "25", "29.97",
// "30000/1001", "50", or any positive rational "N/D".
func ParseRate(s string) (Rate, error) {
	switch strings.TrimSpace(s) {
	case "23.976", "24000/1001":
		return Rate{24000, 1001}, nil
	case "24":
		return Rate{24, 1}, nil
	case "25":
		return Rate{25, 1}, nil
	case "29.97", "30000/1001":
		return Rate{30000, 1001}, nil
	case "50":
		return Rate{50, 1}, nil
	case "59.94", "60000/1001":
		return Rate{60000, 1001}, nil
	case "60":
		return Rate{60, 1}, nil
	}
	if strings.Contains(s, "/") {
		parts := strings.SplitN(s, "/", 2)
		n, err1 := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
		d, err2 := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
		if err1 == nil && err2 == nil && n > 0 && d > 0 {
			return Rate{n, d}, nil
		}
	}
	return Rate{}, New(CodeBadRate, ErrBadRate, fmt.Sprintf("%q", s))
}

// Timecode is a SMPTE-style timecode anchored to a Rate.
type Timecode struct {
	Rate     Rate
	Frames   int64
	DropFlag bool
}

// ParseTimecode parses "HH:MM:SS:FF" (NDF) or "HH:MM:SS;FF" (drop-frame).
func ParseTimecode(s string, r Rate) (Timecode, error) {
	if len(s) != 11 || s[2] != ':' || s[5] != ':' {
		return Timecode{}, New(CodeBadTimecode, ErrBadTimecode, fmt.Sprintf("%q", s))
	}
	sep := s[8]
	if sep != ':' && sep != ';' {
		return Timecode{}, New(CodeBadTimecode, ErrBadTimecode, fmt.Sprintf("%q", s))
	}
	fields := []int64{}
	for _, part := range []string{s[0:2], s[3:5], s[6:8], s[9:11]} {
		v, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return Timecode{}, New(CodeBadTimecode, ErrBadTimecode, fmt.Sprintf("%q", s))
		}
		fields = append(fields, v)
	}
	h, m, sec, f := fields[0], fields[1], fields[2], fields[3]
	if sep == ';' {
		if r.Num != 30000 || r.Den != 1001 {
			return Timecode{}, New(CodeBadRate, ErrBadRate,
				fmt.Sprintf("drop-frame requires 29.97, got %s", r))
		}
		frames, err := DropFrameToFrames(h, m, sec, f)
		if err != nil {
			return Timecode{}, err
		}
		return Timecode{Rate: r, Frames: frames, DropFlag: true}, nil
	}
	if err := ValidateNDF(h, m, sec, f, r); err != nil {
		return Timecode{}, err
	}
	return Timecode{Rate: r, Frames: NDFToFrames(h, m, sec, f, r)}, nil
}

// DropFrameToFrames converts a 29.97 drop-frame label to a frame index.
// Labels landing on a dropped frame number are rejected.
func DropFrameToFrames(h, m, s, f int64) (int64, error) {
	if h < 0 || m < 0 || s < 0 || f < 0 || m >= 60 || s >= 60 || f >= 30 || h >= 24 {
		return 0, New(CodeFieldRange, ErrFieldRange,
			fmt.Sprintf("drop-frame field out of range: %02d:%02d:%02d;%02d", h, m, s, f))
	}
	if m%10 != 0 && s == 0 && f < 2 {
		return 0, New(CodeDropFrame, ErrDropFrame,
			fmt.Sprintf("label %02d:%02d:%02d;%02d is a dropped frame", h, m, s, f))
	}
	totalMinutes := h*60 + m
	labelFrames := (h*3600+m*60+s)*30 + f
	return labelFrames - 2*(totalMinutes-totalMinutes/10), nil
}

// FramesToDropFrame renders a frame index as drop-frame components.
func FramesToDropFrame(frames int64) (h, m, s, f int64, err error) {
	if frames < 0 {
		return 0, 0, 0, 0, New(CodeNegative, ErrNegative, fmt.Sprintf("frame %d", frames))
	}
	d := frames / 17982
	rem := frames % 17982
	labeled := frames + 18*d
	if rem > 1 {
		labeled += 2 * ((rem - 2) / 1798)
	}
	f = labeled % 30
	s = (labeled / 30) % 60
	m = (labeled / (30 * 60)) % 60
	h = labeled / (30 * 3600)
	return h, m, s, f, nil
}

// DFToNanos converts a drop-frame frame index to nanoseconds at 30000/1001.
func DFToNanos(frames int64) (int64, error) {
	return Rate2997.FrameToNanos(frames)
}
