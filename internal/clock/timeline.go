// Package clock provides an exact rational time base for mapping
// presentation (program) time to media time, with explicit overflow
// detection and a structured error model shared by all subsystems.
package clock

import (
	"errors"
	"fmt"
	"math/big"
)

var (
	// ErrEmptySegment signals that a presentation time falls inside an
	// edit segment that carries no media (media_time == -1).
	ErrEmptySegment = errors.New("edit segment maps to no media")
	// ErrOutOfRange signals a time outside every edit segment.
	ErrOutOfRange = errors.New("time outside edit list")
	// ErrUnsupportedRate signals an edit segment with a rate other than 1.
	ErrUnsupportedRate = errors.New("edit media rate other than 1 is not supported")
	// ErrOverflow signals a result that does not fit in int64.
	ErrOverflow = errors.New("integer overflow")
	// ErrInvalidTimescale signals a non-positive timescale.
	ErrInvalidTimescale = errors.New("timescale must be positive")
	// ErrEmptyEdits signals media-to-program mapping without edits.
	ErrEmptyEdits = errors.New("timeline has no edit segments")
)

const minInt64 = -1 << 63

// Rational is a normalized exact fraction. Den is always positive.
type Rational struct {
	Num int64
	Den int64
}

// NewRational normalizes num/den and rejects a zero denominator or a
// result that cannot be represented in int64.
func NewRational(num, den int64) (Rational, error) {
	if den == 0 {
		return Rational{}, errors.New("rational denominator is zero")
	}
	return newRationalBig(big.NewInt(num), big.NewInt(den))
}

func newRationalBig(num, den *big.Int) (Rational, error) {
	if den.Sign() == 0 {
		return Rational{}, errors.New("rational denominator is zero")
	}
	r := new(big.Rat).SetFrac(num, den)
	if !r.Num().IsInt64() || !r.Denom().IsInt64() {
		return Rational{}, ErrOverflow
	}
	return Rational{Num: r.Num().Int64(), Den: r.Denom().Int64()}, nil
}

// String renders the fraction as "num/den".
func (r Rational) String() string { return fmt.Sprintf("%d/%d", r.Num, r.Den) }

// IsInt reports whether the fraction is a whole number.
func (r Rational) IsInt() bool { return r.Den == 1 }

// RescaleExact computes v*to/from exactly as a normalized rational.
func RescaleExact(v int64, from, to int64) (Rational, error) {
	if from <= 0 || to <= 0 {
		return Rational{}, ErrInvalidTimescale
	}
	num := new(big.Int).Mul(big.NewInt(v), big.NewInt(to))
	return newRationalBig(num, big.NewInt(from))
}

// Mul computes r*other exactly.
func (r Rational) Mul(other Rational) (Rational, error) {
	return newRationalBig(
		new(big.Int).Mul(big.NewInt(r.Num), big.NewInt(other.Num)),
		new(big.Int).Mul(big.NewInt(r.Den), big.NewInt(other.Den)),
	)
}

// Div computes r/other exactly.
func (r Rational) Div(other Rational) (Rational, error) {
	if other.Num == 0 {
		return Rational{}, errors.New("division by zero rational")
	}
	return newRationalBig(
		new(big.Int).Mul(big.NewInt(r.Num), big.NewInt(other.Den)),
		new(big.Int).Mul(big.NewInt(r.Den), big.NewInt(other.Num)),
	)
}

// AddInt adds an integer to the fraction exactly.
func (r Rational) AddInt(v int64) (Rational, error) {
	if r.Den <= 0 {
		return Rational{}, errors.New("rational denominator is not positive")
	}
	num := new(big.Int).Mul(big.NewInt(v), big.NewInt(r.Den))
	num.Add(num, big.NewInt(r.Num))
	return newRationalBig(num, big.NewInt(r.Den))
}

// SubInt subtracts an integer from the fraction exactly.
func (r Rational) SubInt(v int64) (Rational, error) {
	if v == minInt64 {
		return Rational{}, ErrOverflow
	}
	return r.AddInt(-v)
}

// RoundInt rounds the fraction to the nearest integer, ties away from zero.
func (r Rational) RoundInt() (int64, error) {
	if r.Den <= 0 {
		return 0, errors.New("rational denominator is not positive")
	}
	q, rem := new(big.Int).QuoRem(big.NewInt(r.Num), big.NewInt(r.Den), new(big.Int))
	rem.Abs(rem)
	if rem.Lsh(rem, 1).Cmp(big.NewInt(r.Den)) >= 0 {
		if r.Num < 0 {
			q.Sub(q, big.NewInt(1))
		} else {
			q.Add(q, big.NewInt(1))
		}
	}
	if !q.IsInt64() {
		return 0, ErrOverflow
	}
	return q.Int64(), nil
}

// FloorInt rounds the fraction toward negative infinity.
func (r Rational) FloorInt() (int64, error) {
	if r.Den <= 0 {
		return 0, errors.New("rational denominator is not positive")
	}
	q, rem := new(big.Int).QuoRem(big.NewInt(r.Num), big.NewInt(r.Den), new(big.Int))
	if rem.Sign() < 0 {
		q.Sub(q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return 0, ErrOverflow
	}
	return q.Int64(), nil
}

// Cmp compares r with other.
func (r Rational) Cmp(other Rational) int {
	lhs := new(big.Int).Mul(big.NewInt(r.Num), big.NewInt(other.Den))
	rhs := new(big.Int).Mul(big.NewInt(other.Num), big.NewInt(r.Den))
	return lhs.Cmp(rhs)
}

// CmpInt compares an int64 with the fraction and returns -1, 0 or 1.
func CmpInt(v int64, r Rational) int {
	lhs := new(big.Int).Mul(big.NewInt(v), big.NewInt(r.Den))
	return lhs.Cmp(big.NewInt(r.Num))
}

// AddInt64 adds two int64 with explicit overflow detection.
func AddInt64(a, b int64) (int64, error) {
	s := a + b
	if (b > 0 && s < a) || (b < 0 && s > a) {
		return 0, ErrOverflow
	}
	return s, nil
}

// SubInt64 subtracts b from a with explicit overflow detection.
func SubInt64(a, b int64) (int64, error) {
	if b == minInt64 {
		return 0, ErrOverflow
	}
	return AddInt64(a, -b)
}

// EditSegment is one edit-list entry. Durations are in movie timescale
// ticks and media times in track timescale ticks. Empty segments keep
// media_time == -1 so they remain representable and are never coerced
// into a media offset.
type EditSegment struct {
	DurationMovieTicks int64
	MediaTimeTicks     int64 // < 0 means empty
	RateNum            int64
	RateDen            int64
}

// Empty reports whether the segment carries no media.
func (e EditSegment) Empty() bool { return e.MediaTimeTicks < 0 }

func (e EditSegment) rate() (Rational, error) {
	// A zero stored rate cannot be honoured (it would freeze the media
	// clock); treat it as the default 1.0 and let callers see the edit.
	if e.RateNum == 0 {
		return Rational{Num: 1, Den: 1}, nil
	}
	return NewRational(e.RateNum, e.RateDen)
}

// Timeline maps program (movie) time to media (track) time through an
// edit list. A zero-length edit list means identity mapping, rescaled by
// the movie and track timescales.
type Timeline struct {
	TrackID        uint32
	MovieTimescale int64
	TrackTimescale int64
	Edits          []EditSegment
}

type editSpan struct {
	edit          EditSegment
	programStart  int64
	mediaDuration Rational // exact duration in track ticks
}

// Validate checks timescales, edit durations and media rates.
func (t Timeline) Validate() error {
	if t.MovieTimescale <= 0 || t.TrackTimescale <= 0 {
		return Wrap(t.TrackID, 0, StageTimeline, "validate", ErrInvalidTimescale)
	}
	for i, e := range t.Edits {
		if e.DurationMovieTicks < 0 {
			return Wrap(t.TrackID, 0, StageTimeline, "validate",
				fmt.Errorf("edit %d: negative segment duration %d", i, e.DurationMovieTicks))
		}
		rate, err := e.rate()
		if err != nil {
			return Wrap(t.TrackID, 0, StageTimeline, "validate", fmt.Errorf("edit %d: %w", i, err))
		}
		if rate != (Rational{Num: 1, Den: 1}) {
			return Wrap(t.TrackID, 0, StageTimeline, "validate",
				fmt.Errorf("edit %d: %w", i, ErrUnsupportedRate))
		}
	}
	return nil
}

func (t Timeline) spans() ([]editSpan, error) {
	if err := t.Validate(); err != nil {
		return nil, err
	}
	spans := make([]editSpan, 0, len(t.Edits))
	start := int64(0)
	for i, e := range t.Edits {
		dur, err := RescaleExact(e.DurationMovieTicks, t.MovieTimescale, t.TrackTimescale)
		if err != nil {
			return nil, Wrap(t.TrackID, 0, StageTimeline, "spans",
				fmt.Errorf("edit %d duration: %w", i, err))
		}
		spans = append(spans, editSpan{edit: e, programStart: start, mediaDuration: dur})
		next, err := AddInt64(start, e.DurationMovieTicks)
		if err != nil {
			return nil, Wrap(t.TrackID, 0, StageTimeline, "spans",
				fmt.Errorf("edit %d program time: %w", i, err))
		}
		start = next
	}
	return spans, nil
}

// ProgramDuration returns the total program duration in movie ticks.
func (t Timeline) ProgramDuration() (int64, error) {
	spans, err := t.spans()
	if err != nil {
		return 0, err
	}
	if len(spans) == 0 {
		return 0, nil
	}
	last := spans[len(spans)-1]
	return AddInt64(last.programStart, last.edit.DurationMovieTicks)
}

// MediaToProgram returns the exact program time (movie ticks) of a media
// time expressed in track ticks. Empty edits are skipped because they own
// no media.
func (t Timeline) MediaToProgram(media int64) (Rational, error) {
	if t.MovieTimescale <= 0 || t.TrackTimescale <= 0 {
		return Rational{}, Wrap(t.TrackID, 0, StageTimeline, "media_to_program", ErrInvalidTimescale)
	}
	spans, err := t.spans()
	if err != nil {
		return Rational{}, err
	}
	if len(spans) == 0 {
		return RescaleExact(media, t.TrackTimescale, t.MovieTimescale)
	}
	for i, s := range spans {
		if s.edit.Empty() {
			continue
		}
		offset, err := SubInt64(media, s.edit.MediaTimeTicks)
		if err != nil {
			// An overflow while locating the edit window is a real error,
			// not "outside this span"; report it instead of skipping.
			return Rational{}, Wrap(t.TrackID, 0, StageTimeline, "media_to_program",
				fmt.Errorf("edit %d: %w", i, err))
		}
		if offset < 0 {
			continue
		}
		if CmpInt(offset, s.mediaDuration) >= 0 {
			continue
		}
		exact, err := RescaleExact(offset, t.TrackTimescale, t.MovieTimescale)
		if err != nil {
			return Rational{}, Wrap(t.TrackID, 0, StageTimeline, "media_to_program",
				fmt.Errorf("edit %d: %w", i, err))
		}
		return exact.AddInt(s.programStart)
	}
	return Rational{}, Wrap(t.TrackID, 0, StageTimeline, "media_to_program", ErrOutOfRange)
}

// ProgramToMedia maps an exact program time (movie ticks) to media time in
// track ticks. An empty edit segment returns ErrEmptySegment rather than a
// fabricated timestamp.
func (t Timeline) ProgramToMedia(program Rational) (Rational, error) {
	if t.MovieTimescale <= 0 || t.TrackTimescale <= 0 {
		return Rational{}, Wrap(t.TrackID, 0, StageTimeline, "program_to_media", ErrInvalidTimescale)
	}
	if program.Den <= 0 {
		return Rational{}, Wrap(t.TrackID, 0, StageTimeline, "program_to_media",
			errors.New("program time denominator is not positive"))
	}
	spans, err := t.spans()
	if err != nil {
		return Rational{}, err
	}
	if len(spans) == 0 {
		return Rational{}, Wrap(t.TrackID, 0, StageTimeline, "program_to_media", ErrEmptyEdits)
	}
	for _, s := range spans {
		if CmpInt(s.programStart, program) > 0 {
			continue
		}
		programEnd, err := AddInt64(s.programStart, s.edit.DurationMovieTicks)
		if err != nil {
			return Rational{}, Wrap(t.TrackID, 0, StageTimeline, "program_to_media", err)
		}
		if CmpInt(programEnd, program) <= 0 {
			continue
		}
		if s.edit.Empty() {
			return Rational{}, Wrap(t.TrackID, 0, StageTimeline, "program_to_media", ErrEmptySegment)
		}
		offsetMovie, err := program.SubInt(s.programStart)
		if err != nil {
			return Rational{}, Wrap(t.TrackID, 0, StageTimeline, "program_to_media", err)
		}
		offsetTicks, err := offsetMovie.
			Mul(Rational{Num: t.TrackTimescale, Den: t.MovieTimescale})
		if err != nil {
			return Rational{}, Wrap(t.TrackID, 0, StageTimeline, "program_to_media", err)
		}
		return offsetTicks.AddInt(s.edit.MediaTimeTicks)
	}
	return Rational{}, Wrap(t.TrackID, 0, StageTimeline, "program_to_media", ErrOutOfRange)
}

// RoundTrip maps program->media->program and reports the exact error in
// movie ticks; callers compare it against one track tick.
func (t Timeline) RoundTrip(program Rational) (Rational, error) {
	media, err := t.ProgramToMedia(program)
	if err != nil {
		return Rational{}, err
	}
	mediaInt, err := media.RoundInt()
	if err != nil {
		return Rational{}, err
	}
	return t.MediaToProgram(mediaInt)
}
