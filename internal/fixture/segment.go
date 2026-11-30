package fixture

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
)

// Interval is a half-open byte interval [From, To) recorded with each fault.
type Interval struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

// FaultKind identifies one of the four injectable fault classes.
type FaultKind string

const (
	FaultGap          FaultKind = "gap"
	FaultTfdtBackstep FaultKind = "tfdt-backstep"
	FaultTruncated    FaultKind = "truncated"
	FaultChecksum     FaultKind = "checksum"
)

// RepSpec describes one generated representation's encapsulation.
type RepSpec struct {
	Name      string
	Timescale uint32
	TrackID   uint32
	Video     bool
	TfdtV1    bool // true -> 8-byte tfdt (v1), false -> 4-byte tfdt (v0)
}

// DefaultReps returns the two demo representations. The low representation is
// 96 kHz audio with a 32-bit tfdt; the high representation is video on the
// native 90 kHz RTP clock with a 64-bit tfdt. At 96 kHz one timescale tick is
// smaller than one shared tick, so floor conversions stay non-exact (rounding
// metadata is exercised) while the two-way quantization error can never exceed
// one shared tick, keeping aligned representations inside the tolerance.
func DefaultReps() []RepSpec {
	return []RepSpec{
		{Name: "low", Timescale: 96000, TrackID: 1, Video: false, TfdtV1: false},
		{Name: "high", Timescale: 90000, TrackID: 2, Video: true, TfdtV1: true},
	}
}

// Fault is the generator's exact record of an injected fault, including the
// byte offset the scanner is expected to report.
type Fault struct {
	Kind           FaultKind `json:"kind"`
	Representation string    `json:"representation"`
	File           string    `json:"file"`
	Offset         int64     `json:"offset"`
	BoxType        string    `json:"box_type"`
	ExpectedSeq    uint32    `json:"expected_seq"`
	ActualSeq      uint32    `json:"actual_seq"`
	TfdtRaw        uint64    `json:"tfdt_raw"`
	PrevTfdtRaw    uint64    `json:"prev_tfdt_raw"`
	Interval       Interval  `json:"interval"`
}

// InitFile is one representation's generated init segment.
type InitFile struct {
	Rep  RepSpec
	Name string
	Data []byte
}

// SegmentFile is one generated media segment plus its checksum sidecar value.
type SegmentFile struct {
	Rep       RepSpec
	Name      string
	Index     int
	Data      []byte
	Checksum  string // hex SHA-256 of the ORIGINAL mdat payload
	Sequence  uint32
	TfdtRaw   uint64
	TfdtBytes int
	Fault     *Fault
}

// Bundle is the full in-memory fixture set for one demo run.
type Bundle struct {
	Seed      int64
	Inits     []InitFile
	Segments  []SegmentFile
	Faults    []Fault
	GridStep  uint64 // shared-clock ticks between nominal boundaries
	GridStart uint64 // shared-clock tick of the first nominal boundary
	RangeMs   int64
}

// Shared grid constants (see clock rationale in package docs / tests):
// boundaries sit at 300 + k*1799 shared ticks. 1799 is coprime with both
// representation timescales, forcing recorded rounding on every boundary,
// while floor-quantized conversions stay within 1 tick of each other.
const (
	gridStart    uint64 = 300
	gridStep     uint64 = 1799
	sharedHz     uint64 = 90000
	payloadBytes        = 64
)

// Generate builds all init segments and media segments for the given reps and
// injects every requested fault class at deterministic, seed-derived slots.
func Generate(seed int64, rangeMs int64, reps []RepSpec, inject []FaultKind) *Bundle {
	n := int(rangeMs / 20) // 20 ms nominal segments -> 6 for range 0:120
	b := &Bundle{
		Seed: seed, RangeMs: rangeMs,
		GridStep: gridStep, GridStart: gridStart,
	}
	for _, rep := range reps {
		b.Inits = append(b.Inits, InitFile{
			Rep: rep, Name: rep.Name + "/init.mp4",
			Data: InitSegment(rep.Timescale, rep.TrackID, rep.Video),
		})
		for i := 0; i < n; i++ {
			b.Segments = append(b.Segments, makeSegment(seed, rep, i, n))
		}
	}
	injectFaults(b, seed, n, inject)
	return b
}

// sharedToScale converts an exact shared-clock tick into a representation
// timescale tick, truncating the fractional remainder (floor).
func sharedToScale(tick, timescale uint64) uint64 {
	return tick * timescale / sharedHz
}

func makeSegment(seed int64, rep RepSpec, idx, n int) SegmentFile {
	sharedTick := gridStart + uint64(idx)*gridStep
	tfdt := sharedToScale(sharedTick, uint64(rep.Timescale))
	nextTick := gridStart + uint64(idx+1)*gridStep
	duration := uint32(sharedToScale(nextTick, uint64(rep.Timescale)) - tfdt)

	seq := uint32(idx + 1)
	payload := deterministicPayload(seed, rep.Name, idx)
	data := buildSegment(rep, seq, tfdt, duration, payload)
	sum := sha256.Sum256(payload)

	return SegmentFile{
		Rep: rep, Name: fmt.Sprintf("%s/seg%05d.m4s", rep.Name, idx),
		Index: idx, Data: data, Checksum: hex.EncodeToString(sum[:]),
		Sequence: seq, TfdtRaw: tfdt,
		TfdtBytes: tfdtWidth(rep),
	}
}

func tfdtWidth(rep RepSpec) int {
	if rep.TfdtV1 {
		return 8
	}
	return 4
}

func buildSegment(rep RepSpec, seq uint32, tfdt uint64, duration uint32, payload []byte) []byte {
	mfhd := fullBox("mfhd", 0, 0, u32(seq))
	tfhd := fullBox("tfhd", 0, 0x020000, u32(rep.TrackID)) // default-base-is-moof
	var tfdtBox []byte
	if rep.TfdtV1 {
		tfdtBox = fullBox("tfdt", 1, 0, u64(tfdt))
	} else {
		tfdtBox = fullBox("tfdt", 0, 0, u32(uint32(tfdt)))
	}
	// The trun data_offset is relative to the moof origin and must point at
	// the mdat payload, so it is the final moof size plus the 8-byte mdat
	// header. Build a provisional moof to measure that size, accounting for
	// the trun box itself (a fixed-size box here, so the measure stays exact).
	trunPlaceholder := fullBox("trun", 0, 0x000301, make([]byte, 16))
	provisionalMoof := box("moof", box("traf", concat(mfhd, tfhd, tfdtBox, trunPlaceholder)))
	dataOffset := uint32(len(provisionalMoof) + 8)
	trunBody := concat(u32(1), u32(dataOffset), u32(duration), u32(uint32(len(payload))))
	trun := fullBox("trun", 0, 0x000301, trunBody)
	moof := box("moof", box("traf", concat(mfhd, tfhd, tfdtBox, trun)))
	mdat := box("mdat", payload)
	return concat(ftyp("styp", "msdh", "msdh", "msix"), moof, mdat)
}

// deterministicPayload returns 64 bytes derived solely from (seed, rep, idx).
func deterministicPayload(seed int64, rep string, idx int) []byte {
	src := rand.NewSource(seed*1_000_003 + int64(idx)*97 + int64(rep[0])*31)
	rng := rand.New(src)
	out := make([]byte, payloadBytes)
	_, _ = rng.Read(out)
	return out
}

// SeedByte returns a deterministic in-payload byte position 0..63.
func (s *SegmentFile) SeedByte() byte {
	return byte((s.SeedOffset()) % payloadBytes)
}

// SeedOffset is the deterministic value used to choose the flipped byte.
func (s *SegmentFile) SeedOffset() int { return int(s.TfdtRaw ^ uint64(s.Sequence)) }
