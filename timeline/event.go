package timeline

import (
	"fmt"
	"sort"
)

// Kind classifies timed items that share one media timeline.
type Kind string

const (
	KindDownload Kind = "download" // ID3 in-band carriage
	KindEMSG     Kind = "emsg"
	KindSEI      Kind = "sei"
	KindSubtitle Kind = "subtitle"
	KindChapter  Kind = "chapter"
	KindSample   Kind = "sample"
)

// Track IDs are stable, human-readable labels used in diagnostics.
const (
	TrackVideo    = "video"
	TrackAudio    = "audio"
	TrackSubtitle = "subtitle"
	TrackID3      = "id3"
	TrackRTP      = "rtp"
)

// Event is a timed item anchored on a single track's timebase. Start is the
// decode/presentation instant in ticks; Duration may be zero when the source
// does not express one.
type Event struct {
	Kind     Kind      `json:"kind"`
	Track    string    `json:"track,omitempty"`
	Start    Tick      `json:"start"`
	Duration uint64    `json:"duration,omitempty"`
	Source   SourceLoc `json:"source"`
	// Key is the payload identity used for duplicate detection. Duplicates
	// are only collapsed when Kind, Start and Key all match.
	Key string `json:"key,omitempty"`
	// Payload is the raw metadata payload, kept out of the manifest so that
	// digests stay stable and binary media never leaks into JSON.
	Payload []byte `json:"-"`
}

// CompareInstantFrac orders events across timebases without conversion
// error. It returns ErrTimebaseMismatch only if a timebase is unusable.
func CompareInstantFrac(a, b Tick) (int, error) {
	if err := a.TB.Valid(); err != nil {
		return 0, err
	}
	if err := b.TB.Valid(); err != nil {
		return 0, err
	}
	return a.Rat().Cmp(b.Rat()), nil
}

// Less orders events deterministically: media instant first, then kind,
// track, and source offset. The ordering is total so that manifest digests are
// reproducible. It returns an error if either start is
// unrepresentable, so callers cannot accidentally accept corrupt input.
func Less(a, b Event) (bool, error) {
	c, err := CompareInstantFrac(a.Start, b.Start)
	if err != nil {
		return false, err
	}
	if c != 0 {
		return c < 0, nil
	}
	if a.Kind != b.Kind {
		return a.Kind < b.Kind, nil
	}
	if a.Track != b.Track {
		return a.Track < b.Track, nil
	}
	if a.Source.Path != b.Source.Path {
		return a.Source.Path < b.Source.Path, nil
	}
	if a.Source.Offset != b.Source.Offset {
		return a.Source.Offset < b.Source.Offset, nil
	}
	return a.Key < b.Key, nil
}

// SortEvents orders events in place and returns an error naming the first
// corrupt start it cannot represent. Every event is validated up front: sorting
// alone would never inspect a slice of length one.
func SortEvents(events []Event) error {
	for _, e := range events {
		if err := e.Start.TB.Valid(); err != nil {
			return fmt.Errorf("event at %s: %w", e.Source, err)
		}
	}
	var firstErr error
	sort.SliceStable(events, func(i, j int) bool {
		less, err := Less(events[i], events[j])
		if err != nil && firstErr == nil {
			firstErr = fmt.Errorf("event at %s: %w", events[i].Source, err)
		}
		return less
	})
	return firstErr
}

// Deduper collapses repeated carriage of the same timed item. A repeat is the
// same Kind+Track+Start+Key. The first occurrence in source order wins; later
// ones are reported so they still appear in diagnostics.
type Deduper struct {
	seen map[string]SourceLoc
}

// NewDeduper returns an empty deduper.
func NewDeduper() *Deduper { return &Deduper{seen: map[string]SourceLoc{}} }

func dedupKey(e Event) string {
	return fmt.Sprintf("%s|%s|%d|%s", e.Kind, e.Track, e.Start.Value, e.Key)
}

// Observe records the event and returns true if it is a first occurrence.
// For a duplicate it returns the original location for diagnostics.
func (d *Deduper) Observe(e Event) (first bool, original SourceLoc) {
	k := dedupKey(e)
	if prev, ok := d.seen[k]; ok {
		return false, prev
	}
	d.seen[k] = e.Source
	return true, SourceLoc{}
}
