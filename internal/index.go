package internal

import (
	"sort"
	"sync"
)

// SegmentState is the lifecycle state of an indexed segment.
type SegmentState string

const (
	StateIndexed   SegmentState = "indexed"   // parsed and indexed
	StateVerified  SegmentState = "verified"  // checksum and boundaries verified
	StateFaulted   SegmentState = "faulted"   // failed verification; never a resume source
	StateCompleted SegmentState = "completed" // output materialized and confirmed
)

// IndexEntry is one segment's durable index record.
type IndexEntry struct {
	Rep             string        `json:"rep"`
	Path            string        `json:"path"`
	Index           int           `json:"index"`
	Sequence        uint32        `json:"sequence"`
	State           SegmentState  `json:"state"`
	ContentFP       string        `json:"content_fp"`
	PayloadFP       string        `json:"payload_fp"`
	Encapsulation   Encapsulation `json:"encapsulation"`
	MetadataVersion string        `json:"metadata_version"`
	StartTick       uint64        `json:"start_tick"`
	EndTick         uint64        `json:"end_tick"`
	OutputSHA       string        `json:"output_sha"`
}

// SegmentIndex is the per-group index of segments and their verification
// state. A replaced path is removed immediately so an old index can never
// point at replaced content.
type SegmentIndex struct {
	mu    sync.RWMutex
	byKey map[string]*IndexEntry // key: rep + "\x00" + path
	order []string               // rep/path insertion order for stable iteration
}

// NewSegmentIndex returns an empty index.
func NewSegmentIndex() *SegmentIndex {
	return &SegmentIndex{byKey: map[string]*IndexEntry{}}
}

func indexKey(rep, path string) string { return rep + "\x00" + path }

// Upsert inserts or replaces an entry and records it in iteration order.
func (ix *SegmentIndex) Upsert(e IndexEntry) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	k := indexKey(e.Rep, e.Path)
	if _, ok := ix.byKey[k]; !ok {
		ix.order = append(ix.order, k)
	}
	cp := e
	ix.byKey[k] = &cp
}

// Get fetches an entry.
func (ix *SegmentIndex) Get(rep, path string) (*IndexEntry, bool) {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	e, ok := ix.byKey[indexKey(rep, path)]
	if !ok {
		return nil, false
	}
	cp := *e
	return &cp, true
}

// SetState updates a segment's lifecycle state.
func (ix *SegmentIndex) SetState(rep, path string, state SegmentState) bool {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	e, ok := ix.byKey[indexKey(rep, path)]
	if !ok {
		return false
	}
	e.State = state
	return true
}

// SetOutputSHA records the checksum of a materialized output segment.
func (ix *SegmentIndex) SetOutputSHA(rep, path, sha string) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if e, ok := ix.byKey[indexKey(rep, path)]; ok {
		e.OutputSHA = sha
	}
}

// InvalidatePath removes every entry for a path across all representations
// (content replacement: old index must not survive).
func (ix *SegmentIndex) InvalidatePath(path string) int {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	n := 0
	for k, e := range ix.byKey {
		if e.Path == path {
			delete(ix.byKey, k)
			n++
		}
	}
	if n > 0 {
		kept := ix.order[:0]
		for _, k := range ix.order {
			if _, ok := ix.byKey[k]; ok {
				kept = append(kept, k)
			}
		}
		ix.order = kept
	}
	return n
}

// InvalidateEncapsulation drops entries of a rep whose packaging changed.
func (ix *SegmentIndex) InvalidateEncapsulation(rep string, enc Encapsulation) int {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	n := 0
	for k, e := range ix.byKey {
		if e.Rep == rep && e.Encapsulation != enc {
			delete(ix.byKey, k)
			n++
		}
	}
	return n
}

// InvalidateMetadata drops entries whose metadata version changed.
func (ix *SegmentIndex) InvalidateMetadata(version string) int {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	n := 0
	for k, e := range ix.byKey {
		if e.MetadataVersion != version {
			delete(ix.byKey, k)
			n++
		}
	}
	return n
}

// Entries returns a deterministically ordered copy (rep, then segment index).
func (ix *SegmentIndex) Entries() []IndexEntry {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	out := make([]IndexEntry, 0, len(ix.byKey))
	for _, e := range ix.byKey {
		out = append(out, *e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Rep != out[j].Rep {
			return out[i].Rep < out[j].Rep
		}
		return out[i].Index < out[j].Index
	})
	return out
}

// RepEntries returns one representation's entries in index order.
func (ix *SegmentIndex) RepEntries(rep string) []IndexEntry {
	all := ix.Entries()
	out := all[:0]
	for _, e := range all {
		if e.Rep == rep {
			out = append(out, e)
		}
	}
	return out
}

// LastVerified returns the highest-index verified/completed entry of a rep,
// i.e. the safe resume boundary. nil means nothing is reusable.
func (ix *SegmentIndex) LastVerified(rep string) *IndexEntry {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	var best *IndexEntry
	for _, e := range ix.byKey {
		if e.Rep != rep {
			continue
		}
		if e.State != StateVerified && e.State != StateCompleted {
			continue
		}
		if best == nil || e.Index > best.Index {
			cp := *e
			best = &cp
		}
	}
	return best
}

// CountVerified returns the number of reusable segments per representation.
func (ix *SegmentIndex) CountVerified(rep string) int {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	n := 0
	for _, e := range ix.byKey {
		if e.Rep == rep && (e.State == StateVerified || e.State == StateCompleted) {
			n++
		}
	}
	return n
}
