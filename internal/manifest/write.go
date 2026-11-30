// Package manifest writes the deterministic segment manifest.
//
// The manifest is the durable result of a run: the segment plan, the source
// digests it was derived from and a digest of the manifest itself. Output is
// canonical JSON with sorted keys and no timestamps or absolute paths, so two
// runs over the same inputs produce byte-identical output and therefore the
// same manifest_sha256.
package manifest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"

	"mediasync/internal/mserr"
)

// Source records one input's identity and digest.
type Source struct {
	// Role is the logical slot, e.g. "subtitle", "video-0", "rtp-audio".
	Role string `json:"role"`
	// Name is the stable input name, never an absolute path.
	Name string `json:"name"`
	// Digest is the hex SHA-256 of the input bytes.
	Digest string `json:"digest"`
	// Bytes is the input size.
	Bytes int64 `json:"bytes"`
}

// Segment is one manifest segment entry.
type Segment struct {
	Number   int   `json:"number"`
	Start    int64 `json:"start_tic"`
	End      int64 `json:"end_tic"`
	Duration int64 `json:"duration_tic"`
	// Renditions lists the track names cut at this segment, sorted.
	Renditions []string `json:"renditions"`
}

// Document is the full manifest.
type Document struct {
	// Version is the schema version; bump on incompatible changes.
	Version int `json:"version"`
	// Timebase is the canonical ticks per second.
	Timebase int64 `json:"timebase_ticks_per_second"`
	// Sources are sorted by Role then Name.
	Sources []Source `json:"sources"`
	// Segments are ordered by Number.
	Segments []Segment `json:"segments"`
	// Drift records the total absolute drift correction per track.
	Drift []Drift `json:"drift,omitempty"`
	// Errors lists structured error strings for a failed run. When empty the
	// run succeeded and Segments is authoritative.
	Errors []string `json:"errors,omitempty"`
}

// Drift records a track's correction.
type Drift struct {
	Track         string `json:"track"`
	Scale         string `json:"scale"`
	TotalAbsTicks int64  `json:"total_abs_tic"`
}

// currentVersion is the manifest schema version.
const currentVersion = 1

// Build assembles a document, normalising ordering so the digest is
// independent of input order.
func Build(timebase int64, sources []Source, segments []Segment, drift []Drift, errs []string) (*Document, error) {
	if timebase <= 0 {
		return nil, mserr.New(mserr.OutOfBounds, "manifest.build", "timebase must be positive, got %d", timebase)
	}
	d := &Document{
		Version:  currentVersion,
		Timebase: timebase,
		Sources:  append([]Source(nil), sources...),
		Segments: append([]Segment(nil), segments...),
		Drift:    append([]Drift(nil), drift...),
		Errors:   append([]string(nil), errs...),
	}
	sort.SliceStable(d.Sources, func(i, j int) bool {
		if d.Sources[i].Role != d.Sources[j].Role {
			return d.Sources[i].Role < d.Sources[j].Role
		}
		return d.Sources[i].Name < d.Sources[j].Name
	})
	sort.SliceStable(d.Segments, func(i, j int) bool { return d.Segments[i].Number < d.Segments[j].Number })
	sort.SliceStable(d.Drift, func(i, j int) bool { return d.Drift[i].Track < d.Drift[j].Track })
	sort.Strings(d.Errors)
	for i := range d.Segments {
		sort.Strings(d.Segments[i].Renditions)
	}
	if err := d.validate(); err != nil {
		return nil, err
	}
	return d, nil
}

// validate rejects inconsistent segments.
func (d *Document) validate() error {
	var prevEnd int64 = -1
	for i, s := range d.Segments {
		if s.Number != i+1 {
			return mserr.New(mserr.Internal, "manifest.build", "segment number %d out of sequence at index %d", s.Number, i)
		}
		if s.End <= s.Start {
			return mserr.New(mserr.InvalidRange, "manifest.build",
				"segment %d end %d not after start %d", s.Number, s.End, s.Start)
		}
		if s.Duration != s.End-s.Start {
			return mserr.New(mserr.Internal, "manifest.build",
				"segment %d duration %d != %d", s.Number, s.Duration, s.End-s.Start)
		}
		if prevEnd >= 0 && s.Start < prevEnd {
			return mserr.New(mserr.Overlap, "manifest.build",
				"segment %d starts at %d before previous end %d", s.Number, s.Start, prevEnd)
		}
		prevEnd = s.End
	}
	return nil
}

// Bytes renders the canonical JSON bytes.
func (d *Document) Bytes() ([]byte, error) {
	// encoding/json sorts map keys but not struct fields; field order is
	// fixed by the struct definition, which is itself canonical. Indent is
	// disabled so whitespace cannot vary.
	b, err := json.Marshal(d)
	if err != nil {
		return nil, mserr.New(mserr.Internal, "manifest.encode", "marshal: %v", err)
	}
	// json.Marshal does not append a newline; appending exactly one keeps
	// the digest stable whether or not a shell adds one.
	return append(b, '\n'), nil
}

// Digest returns the hex SHA-256 of Bytes().
func (d *Document) Digest() (string, error) {
	b, err := d.Bytes()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// Parse reads a manifest back, used by the checkpoint verifier.
func Parse(b []byte) (*Document, error) {
	var d Document
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return nil, mserr.New(mserr.CheckpointInvalid, "manifest.parse", "decode: %v", err)
	}
	if d.Version != currentVersion {
		return nil, mserr.New(mserr.CheckpointInvalid, "manifest.parse",
			"unsupported manifest version %d", d.Version)
	}
	if err := d.validate(); err != nil {
		return nil, err
	}
	return &d, nil
}
