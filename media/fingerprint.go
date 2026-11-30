package media

import (
	"hash/fnv"
	"sort"
)

// Fingerprint is a stable content hash of one sample's payload plus its
// timing shape, with a back-reference to where the content came from.
type Fingerprint struct {
	Hash        uint64
	Source      string
	SampleIndex int
	StartNS     int64
	DeltaNS     int64
	DuplicateOf string // source of the first occurrence when this is a repeat
}

// FingerprintTable deduplicates fingerprints while retaining every source
// reference. Re-running the same inputs returns the same table: the first
// occurrence is stable and repeated runs never add new duplicate rows.
type FingerprintTable struct {
	first    map[uint64]string // hash -> first source:sample
	rows     []Fingerprint
	dupCount int
}

// NewFingerprintTable creates an empty table.
func NewFingerprintTable() *FingerprintTable {
	return &FingerprintTable{first: make(map[uint64]string)}
}

// sampleHash fingerprints content only: identical payload bytes produce the
// same hash regardless of where or when they appear, which is what makes
// repeated content detectable. Timing is retained on the Fingerprint row for
// auditing rather than folded into the hash.
func sampleHash(s *Sample) uint64 {
	h := fnv.New64a()
	_, _ = h.Write(s.Payload)
	return h.Sum64()
}

// Add indexes one sample and returns its Fingerprint, marking duplicates
// against the first retained occurrence.
func (t *FingerprintTable) Add(source string, s *Sample) Fingerprint {
	hash := sampleHash(s)
	fp := Fingerprint{
		Hash:        hash,
		Source:      source,
		SampleIndex: s.Index,
		StartNS:     s.StartNS,
		DeltaNS:     s.DeltaNS,
	}
	ref := source // table keys use the source segment file only
	if first, ok := t.first[hash]; ok {
		fp.DuplicateOf = first
		t.dupCount++
	} else {
		t.first[hash] = ref
	}
	t.rows = append(t.rows, fp)
	return fp
}

// Rows returns all fingerprints in insertion order.
func (t *FingerprintTable) Rows() []Fingerprint { return t.rows }

// Duplicates returns only repeated-content fingerprints, sorted by source.
func (t *FingerprintTable) Duplicates() []Fingerprint {
	out := make([]Fingerprint, 0)
	for _, r := range t.rows {
		if r.DuplicateOf != "" {
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Source < out[j].Source
	})
	return out
}

// DuplicateCount reports how many samples repeated an earlier fingerprint.
func (t *FingerprintTable) DuplicateCount() int { return t.dupCount }

// ResetFrom replaces this table's internal state with a copy of src's. It is
// used by deterministic replay to swap a partially accumulated table for the
// exactly-rebuilt one without invalidating any held pointer.
func (t *FingerprintTable) ResetFrom(src *FingerprintTable) {
	t.first = make(map[uint64]string, len(src.first))
	for k, v := range src.first {
		t.first[k] = v
	}
	t.rows = append([]Fingerprint(nil), src.rows...)
	t.dupCount = src.dupCount
}
