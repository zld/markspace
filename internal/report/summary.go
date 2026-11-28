package report

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strconv"
)

// TrackSummary is the stable description of one output track.
type TrackSummary struct {
	ID        uint32
	Kind      string
	Codec     string
	Timescale uint32
	Samples   int
}

// SampleRow is one auditable output sample. Every field is stable across runs:
// it identifies the originating source, track and sample, the byte ranges on
// both sides, the raw and repaired presentation timestamps in the source time
// base, the size delta, and the payload hash.
type SampleRow struct {
	Source string
	Track  uint32
	// Sample is the 0-based index in the source track.
	Sample int
	// OutputIndex is the 0-based position on the output timeline.
	OutputIndex  int
	InputOffset  int64
	OutputOffset int64
	PTSRaw       int64
	PTSFixed     int64
	// SourceTimescale is the tick rate PTSRaw, PTSFixed and CorrectionTicks are
	// expressed in.
	SourceTimescale uint32
	// CorrectionTicks is the boundary or origin correction applied to this
	// sample, in source ticks. CorrectedSourceTicks = PTSFixed + CorrectionTicks.
	CorrectionTicks int64
	// OutputTicks is the value written to the file, in the output track's
	// timescale. It equals round(CorrectedSourceTicks * OutputTimescale /
	// SourceTimescale).
	OutputTicks int64
	ByteDelta   int64
	SHA256      string
}

// FaultRow is the stable, path-free rendering of a fault.
type FaultRow struct {
	Stage      string
	Class      string
	Source     string
	Track      uint32
	Sample     int64
	OffsetType string
	Offset     int64
	Message    string
}

// FaultRowOf converts a *Error to its stable row form.
func FaultRowOf(e *Error) FaultRow {
	if e == nil {
		return FaultRow{}
	}
	return FaultRow{
		Stage:      string(e.Stage),
		Class:      string(e.Class),
		Source:     e.Source,
		Track:      e.Track,
		Sample:     e.Sample,
		OffsetType: e.Offset.Type,
		Offset:     e.Offset.Value,
		Message:    e.Message,
	}
}

func (f FaultRow) key() string {
	return string(f.Stage) + "\x00" + string(f.Class) + "\x00" + f.Source + "\x00" +
		strconv.FormatUint(uint64(f.Track), 10) + "\x00" +
		strconv.FormatInt(f.Sample, 10) + "\x00" + f.OffsetType + "\x00" +
		strconv.FormatInt(f.Offset, 10) + "\x00" + f.Message
}

// MappingRow documents an explicit manifest mapping and the offset repair
// applied to it, even when the overall case failed.
type MappingRow struct {
	Source        string
	SourceTrack   uint32
	TargetTrack   uint32
	RawStartPTS   int64
	FixedStartPTS int64
	Offset        int64
}

func (m MappingRow) key() string {
	return m.Source + "\x00" + strconv.FormatUint(uint64(m.SourceTrack), 10) + "\x00" +
		strconv.FormatUint(uint64(m.TargetTrack), 10) + "\x00" +
		strconv.FormatInt(m.RawStartPTS, 10) + "\x00" +
		strconv.FormatInt(m.FixedStartPTS, 10) + "\x00" +
		strconv.FormatInt(m.Offset, 10)
}

// Summary is the complete, deterministic result of one acceptance case.
type Summary struct {
	Case     string
	Tracks   []TrackSummary
	Samples  []SampleRow
	Mappings []MappingRow
	Faults   []FaultRow
}

// AddFaults appends stable rows for err. A Multi contributes every fault; any
// other error contributes its primary fault.
func (s *Summary) AddFaults(err error) {
	if err == nil {
		return
	}
	var m *Multi
	if AsMulti(err, &m) {
		for _, f := range m.Sorted() {
			s.Faults = append(s.Faults, FaultRowOf(f))
		}
		return
	}
	if f := AsFault(err); f != nil {
		s.Faults = append(s.Faults, FaultRowOf(f))
		return
	}
	s.Faults = append(s.Faults, FaultRow{Stage: string(StageInternal), Class: string(ClassInternal), Sample: -1, Message: err.Error()})
}

// AsMulti is a small helper mirroring errors.As for *Multi.
func AsMulti(err error, target **Multi) bool {
	for err != nil {
		if m, ok := err.(*Multi); ok {
			*target = m
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// FirstError renders the primary fault in the compact form used by the CLI
// and by digests. It is empty when the case succeeded.
func (s *Summary) FirstError() string {
	if len(s.Faults) == 0 {
		return ""
	}
	return s.Faults[0].key()
}

// ErrorCount returns the number of recorded faults.
func (s *Summary) ErrorCount() int { return len(s.Faults) }

// Sort normalises ordering so digests are independent of goroutine or map
// iteration order. The caller supplies content; this only orders it.
func (s *Summary) Sort() {
	sort.SliceStable(s.Tracks, func(i, j int) bool { return s.Tracks[i].ID < s.Tracks[j].ID })
	sort.SliceStable(s.Samples, func(i, j int) bool {
		a, b := s.Samples[i], s.Samples[j]
		if a.Track != b.Track {
			return a.Track < b.Track
		}
		return a.OutputIndex < b.OutputIndex
	})
	sort.SliceStable(s.Mappings, func(i, j int) bool { return s.Mappings[i].key() < s.Mappings[j].key() })
	sort.SliceStable(s.Faults, func(i, j int) bool { return s.Faults[i].key() < s.Faults[j].key() })
}

// writeCanonical writes the stable projection of the summary. It must never
// include wall-clock time, temporary directories, or map iteration order.
func (s *Summary) writeCanonical(w io.Writer) {
	fmt.Fprintf(w, "case\x00%s\n", s.Case)
	for _, t := range s.Tracks {
		fmt.Fprintf(w, "track\x00%d\x00%s\x00%s\x00%d\x00%d\n", t.ID, t.Kind, t.Codec, t.Timescale, t.Samples)
	}
	// Samples are ordered by output position, which is already carried in the
	// row; that makes the canonical form independent of insertion order.
	samples := append([]SampleRow(nil), s.Samples...)
	sort.SliceStable(samples, func(i, j int) bool {
		a, b := samples[i], samples[j]
		if a.Track != b.Track {
			return a.Track < b.Track
		}
		return a.OutputIndex < b.OutputIndex
	})
	for _, r := range samples {
		fmt.Fprintf(w, "sample\x00%s\x00%d\x00%d\x00%d\x00%d\x00%d\x00%d\x00%d\x00%d\x00%d\x00%d\x00%d\x00%s\n",
			r.Source, r.Track, r.OutputIndex, r.Sample, r.InputOffset, r.OutputOffset,
			r.PTSRaw, r.PTSFixed, r.SourceTimescale, r.CorrectionTicks, r.OutputTicks,
			r.ByteDelta, r.SHA256)
	}
	for _, m := range s.Mappings {
		fmt.Fprintf(w, "mapping\x00%s\x00%d\x00%d\x00%d\x00%d\x00%d\n",
			m.Source, m.SourceTrack, m.TargetTrack, m.RawStartPTS, m.FixedStartPTS, m.Offset)
	}
	for _, f := range s.Faults {
		fmt.Fprintf(w, "fault\x00%s\n", f.key())
	}
}

// Digest returns the 64-character hexadecimal SHA-256 of the canonical
// summary. It is stable across runs for identical inputs.
func (s *Summary) Digest() string {
	h := sha256.New()
	s.writeCanonical(h)
	return hex.EncodeToString(h.Sum(nil))
}
