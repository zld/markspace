package asset

import (
	"fmt"
	"sort"
)

// ProgramKey identifies a logical program across its media versions.
type ProgramKey string

// TrackKind is the coarse track role used for mapping.
type TrackKind string

const (
	TrackVideo    TrackKind = "video"
	TrackAudio    TrackKind = "audio"
	TrackSubtitle TrackKind = "subtitle"
)

// Interval is a half-open nanosecond range.
type Interval struct {
	Start int64 `json:"start_ns"`
	End   int64 `json:"end_ns"`
}

// Len returns the interval length in nanoseconds.
func (i Interval) Len() int64 { return i.End - i.Start }

// Overlaps reports whether two intervals share any time.
func (i Interval) Overlaps(o Interval) bool { return i.Start < o.End && o.Start < i.End }

// Contains reports whether inner lies fully inside i.
func (i Interval) Contains(inner Interval) bool { return inner.Start >= i.Start && inner.End <= i.End }

// Valid reports a non-empty, non-negative interval.
func (i Interval) Valid() bool { return i.Start >= 0 && i.End > i.Start }

// String renders a stable interval label.
func (i Interval) String() string {
	return fmt.Sprintf("[%d,%d]", i.Start, i.End)
}

// Version is one physical media version mapped to a program.
type Version struct {
	ID          string      `json:"id"` // stable version id, e.g. path digest
	Path        string      `json:"path"`
	Program     ProgramKey  `json:"program"`
	Fingerprint Fingerprint `json:"fingerprint"`
	Span        Interval    `json:"span"`
	// Priority is used only when an explicit rule is supplied; the higher
	// value wins a same-interval conflict. Zero means "no preference".
	Priority int `json:"priority"`
	// Preferred marks an explicit operator choice for a track.
	Preferred bool `json:"preferred"`
}

// TrackSegment binds a track on a version to a time interval and a digest of
// that interval's payload (for subtitles, the parsed cue set).
type TrackSegment struct {
	Program   ProgramKey `json:"program"`
	Kind      TrackKind  `json:"kind"`
	VersionID string     `json:"version_id"`
	Path      string     `json:"path"`
	Interval  Interval   `json:"interval"`
	Digest    string     `json:"digest"`
	Priority  int        `json:"priority"`
	Preferred bool       `json:"preferred"`
}

// PriorityRule is an explicit, auditable ordering rule. Without a matching
// rule a conflicting pair is never resolved automatically.
type PriorityRule struct {
	Program   ProgramKey `json:"program"`
	Kind      TrackKind  `json:"kind"`
	VersionID string     `json:"version_id"`
	Priority  int        `json:"priority"`
	Reason    string     `json:"reason"`
}

// RuleSet is the set of explicit priority rules.
type RuleSet struct {
	Rules []PriorityRule `json:"rules"`
}

// Apply stamps priority and preferred flags onto a segment via exact matches.
func (rs RuleSet) Apply(seg TrackSegment) TrackSegment {
	for _, r := range rs.Rules {
		if r.Program == seg.Program && r.Kind == seg.Kind && r.VersionID == seg.VersionID {
			// Higher priority wins; ties keep the first declared rule so the
			// outcome is deterministic and auditable.
			if r.Priority > seg.Priority {
				seg.Priority = r.Priority
			}
			seg.Preferred = true
		}
	}
	return seg
}

// Conflict is two segments covering the same interval on the same program and
// track but with different digests.
type Conflict struct {
	Program  ProgramKey `json:"program"`
	Kind     TrackKind  `json:"kind"`
	Interval Interval   `json:"interval"`
	A        string     `json:"a_version"`
	B        string     `json:"b_version"`
	DigestA  string     `json:"digest_a"`
	DigestB  string     `json:"digest_b"`
	Resolved bool       `json:"resolved"`
	Chosen   string     `json:"chosen,omitempty"`
	Rule     string     `json:"rule,omitempty"`
}

// TrackCoverage reports how much of the program span a track's declared
// segments cover. Leading or trailing silence is not a defect, so shortfall
// is measured here rather than counted as a missing entry.
type TrackCoverage struct {
	Kind        TrackKind `json:"kind"`
	CoveredNs   int64     `json:"covered_ns"`
	ProgramNs   int64     `json:"program_ns"`
	CoveragePct float64   `json:"coverage_pct"`
}

// Missing is a program/track time span with no covering version.
type Missing struct {
	Program  ProgramKey `json:"program"`
	Kind     TrackKind  `json:"kind"`
	Interval Interval   `json:"interval"`
	Detail   string     `json:"detail"`
}

// Selection is the chosen segment for one covered span.
type Selection struct {
	Kind      TrackKind `json:"kind"`
	Interval  Interval  `json:"interval"`
	VersionID string    `json:"version_id"`
	Digest    string    `json:"digest"`
	Source    string    `json:"source"` // "only" | "priority" | "preferred"
}

// MergeResult is the outcome of merging one program.
type MergeResult struct {
	Program    ProgramKey      `json:"program"`
	Span       Interval        `json:"span"`
	Selections []Selection     `json:"selections"`
	Conflicts  []Conflict      `json:"conflicts"`
	Missing    []Missing       `json:"missing"`
	Coverage   []TrackCoverage `json:"coverage,omitempty"`
	// Complete reports whether every kind is covered by exactly one
	// unambiguous selection.
	Complete bool `json:"complete"`
}

// MergeInput is everything needed to merge a single program.
type MergeInput struct {
	Program  ProgramKey
	Span     Interval
	Kinds    []TrackKind
	Segments []TrackSegment
	Rules    RuleSet
}

// Merge maps segments onto the program span, resolving overlaps by exact
// digest agreement or explicit priority. It lists every gap and every
// unresolved conflict; it never guesses.
func Merge(in MergeInput) MergeResult {
	res := MergeResult{Program: in.Program, Span: in.Span}
	kinds := in.Kinds
	if len(kinds) == 0 {
		kinds = kindsPresent(in.Program, in.Segments)
	}
	for _, kind := range kinds {
		segs := filterKind(in.Segments, in.Program, kind)
		for i := range segs {
			segs[i] = in.Rules.Apply(segs[i])
		}
		sortSegments(segs)
		expected := expectedSpan(in.Span, kind, segs)
		res.Missing = append(res.Missing, findGaps(in.Program, expected, kind, segs)...)
		if cov, ok := coverage(in.Span, kind, segs); ok {
			res.Coverage = append(res.Coverage, cov)
		}
		selections, conflicts := mergeKind(in.Span, kind, segs)
		res.Selections = append(res.Selections, selections...)
		res.Conflicts = append(res.Conflicts, conflicts...)
	}
	// A resolved conflict still requires a choice, but the operator supplied
	// one explicitly, so it does not block completion. Unresolved conflicts
	// and any gap do.
	unresolved := 0
	for _, c := range res.Conflicts {
		if !c.Resolved {
			unresolved++
		}
	}
	res.Complete = unresolved == 0 && len(res.Missing) == 0
	sort.SliceStable(res.Conflicts, func(i, j int) bool {
		a, b := res.Conflicts[i], res.Conflicts[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Interval.Start != b.Interval.Start {
			return a.Interval.Start < b.Interval.Start
		}
		return a.A < b.A
	})
	return res
}

// kindsPresent returns the distinct kinds recorded for a program, in a stable
// video/audio/subtitle order. An empty result means video only.
func kindsPresent(program ProgramKey, segs []TrackSegment) []TrackKind {
	seen := map[TrackKind]bool{}
	for _, s := range segs {
		if s.Program == program {
			seen[s.Kind] = true
		}
	}
	order := []TrackKind{TrackVideo, TrackAudio, TrackSubtitle}
	var out []TrackKind
	for _, k := range order {
		if seen[k] {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		out = []TrackKind{TrackVideo}
	}
	return out
}

func filterKind(segs []TrackSegment, program ProgramKey, kind TrackKind) []TrackSegment {
	var out []TrackSegment
	for _, s := range segs {
		if s.Program == program && s.Kind == kind {
			out = append(out, s)
		}
	}
	return out
}

// sortSegments orders by start, then end, then version ID for determinism.
func sortSegments(segs []TrackSegment) {
	sort.SliceStable(segs, func(i, j int) bool {
		if segs[i].Interval.Start != segs[j].Interval.Start {
			return segs[i].Interval.Start < segs[j].Interval.Start
		}
		if segs[i].Interval.End != segs[j].Interval.End {
			return segs[i].Interval.End < segs[j].Interval.End
		}
		if segs[i].VersionID != segs[j].VersionID {
			return segs[i].VersionID < segs[j].VersionID
		}
		return segs[i].Digest < segs[j].Digest
	})
}

// expectedSpan is the interval a track is required to cover. It defaults to
// the union of that track's own segments clipped to the program span, so
// leading or trailing silence in a subtitle track is not mislabelled as
// missing. Video is expected to cover the program span when it has segments.
func expectedSpan(programSpan Interval, kind TrackKind, segs []TrackSegment) Interval {
	if len(segs) == 0 {
		return programSpan
	}
	start, end := segs[0].Interval.Start, segs[0].Interval.End
	for _, s := range segs[1:] {
		if s.Interval.Start < start {
			start = s.Interval.Start
		}
		if s.Interval.End > end {
			end = s.Interval.End
		}
	}
	// Video must cover the program span; other tracks are judged only over
	// the span they themselves declare, so leading/trailing silence in a
	// subtitle track is not reported as a missing asset.
	if kind == TrackVideo {
		start, end = programSpan.Start, programSpan.End
	}
	start = max64(start, programSpan.Start)
	end = min64(end, programSpan.End)
	if end < start {
		return programSpan
	}
	return Interval{Start: start, End: end}
}

// coverage computes the union coverage of a track within the program span.
func coverage(programSpan Interval, kind TrackKind, segs []TrackSegment) (TrackCoverage, bool) {
	if programSpan.Len() <= 0 {
		return TrackCoverage{}, false
	}
	clipped := clipToSpan(programSpan, segs)
	if len(clipped) == 0 {
		return TrackCoverage{Kind: kind, ProgramNs: programSpan.Len(), CoveragePct: 0}, true
	}
	var covered int64
	cursor := programSpan.Start
	for _, s := range clipped {
		if s.Interval.Start > cursor {
			cursor = s.Interval.Start
		}
		if s.Interval.End > cursor {
			covered += s.Interval.End - cursor
			cursor = s.Interval.End
		}
	}
	pct := float64(covered) / float64(programSpan.Len()) * 100
	return TrackCoverage{Kind: kind, CoveredNs: covered, ProgramNs: programSpan.Len(), CoveragePct: pct}, true
}

// findGaps computes uncovered sub-spans of expected for one kind.
func findGaps(program ProgramKey, expected Interval, kind TrackKind, segs []TrackSegment) []Missing {
	if len(segs) == 0 {
		return []Missing{{Program: program, Kind: kind, Interval: expected,
			Detail: "no segment recorded for this track"}}
	}
	clipped := clipToSpan(expected, segs)
	var missing []Missing
	cursor := expected.Start
	for _, s := range clipped {
		if s.Interval.Start > cursor {
			missing = append(missing, Missing{
				Program:  program,
				Kind:     kind,
				Interval: Interval{Start: cursor, End: s.Interval.Start},
				Detail:   "gap before " + s.VersionID,
			})
		}
		if s.Interval.End > cursor {
			cursor = s.Interval.End
		}
	}
	if cursor < expected.End {
		missing = append(missing, Missing{
			Program:  program,
			Kind:     kind,
			Interval: Interval{Start: cursor, End: expected.End},
			Detail:   "trailing gap",
		})
	}
	return missing
}

// clipToSpan intersects segments with span and drops empty results.
func clipToSpan(span Interval, segs []TrackSegment) []TrackSegment {
	var out []TrackSegment
	for _, s := range segs {
		start := max64(s.Interval.Start, span.Start)
		end := min64(s.Interval.End, span.End)
		if end <= start {
			continue
		}
		c := s
		c.Interval = Interval{Start: start, End: end}
		out = append(out, c)
	}
	sortSegments(out)
	return out
}

// mergeKind builds a boundary sweep over the kind's segments and resolves
// each elementary interval.
func mergeKind(span Interval, kind TrackKind, segs []TrackSegment) ([]Selection, []Conflict) {
	clipped := clipToSpan(span, segs)
	if len(clipped) == 0 {
		return nil, nil
	}
	// Collect boundaries.
	var points []int64
	for _, s := range clipped {
		points = append(points, s.Interval.Start, s.Interval.End)
	}
	sort.Slice(points, func(i, j int) bool { return points[i] < points[j] })
	points = dedupeInts(points)

	var selections []Selection
	var conflicts []Conflict
	for i := 0; i+1 < len(points); i++ {
		a, b := points[i], points[i+1]
		if b <= a {
			continue
		}
		var active []TrackSegment
		for _, s := range clipped {
			if s.Interval.Start <= a && s.Interval.End >= b {
				active = append(active, s)
			}
		}
		if len(active) == 0 {
			continue
		}
		sel, conflict := resolveCell(kind, Interval{Start: a, End: b}, active)
		if conflict != nil {
			// A conflict is always recorded for audit, even when an explicit
			// rule chose a winner. Only a resolved conflict yields a selection.
			conflicts = append(conflicts, *conflict)
			if !conflict.Resolved {
				continue
			}
		}
		selections = append(selections, sel)
	}
	return coalesceSelections(selections), conflicts
}

// resolveCell chooses one segment for an elementary interval. Identical
// digests collapse to one selection; differing digests need explicit priority.
func resolveCell(kind TrackKind, cell Interval, active []TrackSegment) (Selection, *Conflict) {
	digests := map[string]bool{}
	for _, s := range active {
		digests[s.Digest] = true
	}
	if len(digests) == 1 {
		// All overlapping versions agree on content; pick the highest
		// priority then lexical version id for stability.
		chosen := pickBest(active)
		return Selection{Kind: kind, Interval: cell, VersionID: chosen.VersionID, Digest: chosen.Digest, Source: "only"}, nil
	}
	// Conflicting digests: only an explicit rule may decide.
	chosen, ok := pickByPriority(active)
	a, b := active[0], active[1]
	conf := &Conflict{
		Program:  a.Program,
		Kind:     kind,
		Interval: cell,
		A:        a.VersionID,
		B:        b.VersionID,
		DigestA:  a.Digest,
		DigestB:  b.Digest,
	}
	if len(active) > 2 {
		conf.B = active[len(active)-1].VersionID
		conf.DigestB = active[len(active)-1].Digest
	}
	if !ok {
		return Selection{}, conf
	}
	conf.Resolved = true
	conf.Chosen = chosen.VersionID
	conf.Rule = priorityReason(active, chosen)
	return Selection{Kind: kind, Interval: cell, VersionID: chosen.VersionID, Digest: chosen.Digest, Source: "priority"}, conf
}

// pickBest selects deterministically when all digests agree.
func pickBest(active []TrackSegment) TrackSegment {
	best := active[0]
	for _, s := range active[1:] {
		if s.Priority > best.Priority {
			best = s
			continue
		}
		if s.Priority == best.Priority && s.VersionID < best.VersionID {
			best = s
		}
	}
	return best
}

// pickByPriority resolves a conflict only when exactly one active segment is
// explicitly preferred and no other preferred segment ties its priority.
func pickByPriority(active []TrackSegment) (TrackSegment, bool) {
	var preferred []TrackSegment
	for _, s := range active {
		if s.Preferred {
			preferred = append(preferred, s)
		}
	}
	if len(preferred) == 0 {
		return TrackSegment{}, false
	}
	sort.SliceStable(preferred, func(i, j int) bool {
		if preferred[i].Priority != preferred[j].Priority {
			return preferred[i].Priority > preferred[j].Priority
		}
		return preferred[i].VersionID < preferred[j].VersionID
	})
	if len(preferred) > 1 && preferred[0].Priority == preferred[1].Priority {
		// A tie between equally preferred versions is still ambiguous.
		return TrackSegment{}, false
	}
	return preferred[0], true
}

func priorityReason(active []TrackSegment, chosen TrackSegment) string {
	return fmt.Sprintf("explicit priority=%d for %s", chosen.Priority, chosen.VersionID)
}

// coalesceSelections merges adjacent cells with the same version and digest
// so reports stay compact.
func coalesceSelections(sels []Selection) []Selection {
	sort.SliceStable(sels, func(i, j int) bool { return sels[i].Interval.Start < sels[j].Interval.Start })
	var out []Selection
	for _, s := range sels {
		if n := len(out); n > 0 {
			last := &out[n-1]
			if last.VersionID == s.VersionID && last.Digest == s.Digest && last.Interval.End == s.Interval.Start {
				last.Interval.End = s.Interval.End
				continue
			}
		}
		out = append(out, s)
	}
	return out
}

// MapPrograms groups segments by program and merges each.
func MapPrograms(programs []ProgramKey, spans map[ProgramKey]Interval, kinds []TrackKind, segments []TrackSegment, rules RuleSet) []MergeResult {
	var out []MergeResult
	sorted := append([]ProgramKey(nil), programs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	for _, p := range sorted {
		span, ok := spans[p]
		if !ok {
			continue
		}
		out = append(out, Merge(MergeInput{Program: p, Span: span, Kinds: kinds, Segments: segments, Rules: rules}))
	}
	return out
}

// ConflictCount totals unresolved conflicts across results.
func ConflictCount(results []MergeResult) (total, unresolved int) {
	for _, r := range results {
		for _, c := range r.Conflicts {
			total++
			if !c.Resolved {
				unresolved++
			}
		}
	}
	return
}

// MissingCount totals missing spans across results.
func MissingCount(results []MergeResult) int {
	n := 0
	for _, r := range results {
		n += len(r.Missing)
	}
	return n
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func dedupeInts(v []int64) []int64 {
	if len(v) == 0 {
		return v
	}
	out := v[:1]
	for _, x := range v[1:] {
		if x != out[len(out)-1] {
			out = append(out, x)
		}
	}
	return out
}

// SortMissing orders missing spans deterministically.
func SortMissing(m []Missing) {
	sort.SliceStable(m, func(i, j int) bool {
		if m[i].Kind != m[j].Kind {
			return m[i].Kind < m[j].Kind
		}
		return m[i].Interval.Start < m[j].Interval.Start
	})
}
