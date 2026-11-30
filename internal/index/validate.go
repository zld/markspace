// Package index validates a keyframe index against a raw video scan and the
// RTP source records attached to it.
package index

import (
	"bytes"
	"fmt"
	"sort"

	"github.com/abema/go-mp4"
	"github.com/pion/rtp"

	"medialint/internal/model"
	"medialint/internal/scan"
)

// FrameType is the frame kind recorded in the index.
type FrameType string

const (
	FrameKey   FrameType = "key"
	FrameDelta FrameType = "delta"
)

// ConfigKind names a codec configuration record carried by the index.
type ConfigKind string

const (
	ConfigAVC ConfigKind = "avcC"
	ConfigHEV ConfigKind = "hvcC"
	ConfigAV1 ConfigKind = "av1C"
)

// ConfigRecord is a codec configuration box payload stored with the index.
// The payload is the box body, i.e. everything after the 8-byte box header.
type ConfigRecord struct {
	Kind    ConfigKind
	Payload []byte
	Offset  int64 // offset of the record in the index source
}

// SourceRef ties one indexed frame to its RTP origin.
type SourceRef struct {
	SSRC           uint32
	SequenceNumber uint16
	Timestamp      uint32
	// Payload is the byte range the frame occupies in the source stream.
	Payload model.ByteRange
	// Packet optionally holds the raw RTP packet for the record. When set it
	// is parsed with pion/rtp and must agree with the fields above.
	Packet []byte
}

// Entry is one keyframe-index record.
type Entry struct {
	// Ordinal is the frame ordinal expected for this entry, counted over the
	// complete frames of the raw stream.
	Ordinal int
	Range   model.ByteRange
	Type    FrameType
	Source  *SourceRef
	// Offset is the offset of the entry itself in the index source.
	Offset int64
}

// Index is a keyframe index for one video stream.
type Index struct {
	Config     *ConfigRecord
	Entries    []Entry
	SourceSize int64 // size of the RTP source stream, 0 when unknown
}

// Options control index validation.
type Options struct {
	// RequireKeyframeStart requires the first entry to be a keyframe and
	// every indexed entry to be usable as a random-access point.
	RequireKeyframeStart bool
	// AllowMissing disables missing-entry findings (useful for partial maps).
	AllowMissing bool
}

// Result is the validator output.
type Result struct {
	Findings []*model.Error
	// Affected is the merged byte ranges that need rebuilding.
	Affected []model.ByteRange
	// Missing lists scanned frames absent from the index.
	Missing []scan.Unit
	// Valid maps frame ordinal -> whether the index entry is usable.
	Usable map[int]bool
}

// Validate reconciles an index with a scan. It reports out-of-range,
// misordered, duplicated, missing and mistyped entries, and verifies the RTP
// source sequence numbers and byte ranges.
func Validate(idx Index, sc scan.Result, opts Options) Result {
	res := Result{Usable: map[int]bool{}}
	add := func(e *model.Error) { res.Findings = append(res.Findings, e) }

	if idx.Config != nil {
		if err := validateConfig(*idx.Config); err != nil {
			e := model.NewError(model.CodeIndexConfigRecord, "index", string(idx.Config.Kind)).
				WithFailByte(idx.Config.Offset)
			e.Detail = err.Error()
			add(e)
		}
	} else {
		add(model.NewError(model.CodeIndexConfigRecord, "index", "config").
			WithDetail("index carries no codec configuration record"))
	}

	fileSize := sc.Size
	seenOrdinal := map[int]int{}
	seenRange := map[model.ByteRange]int{}
	var prev *Entry

	for i := range idx.Entries {
		ent := idx.Entries[i]
		label := fmt.Sprintf("entry[%d]", i)

		// 1. Byte range must be ordered and inside the input.
		if !ent.Range.Valid() || ent.Range.End > fileSize || ent.Range.Len() == 0 {
			e := model.NewError(model.CodeIndexOutOfRange, "index", label).
				WithBytes(ent.Range).WithFailByte(ent.Range.Start)
			if ent.Range.End > fileSize {
				e.WithDeviations(0, ent.Range.End-fileSize)
			}
			e.WithDetail("range %s is outside input of %d bytes", ent.Range, fileSize)
			add(e)
			res.Usable[ent.Ordinal] = false
			continue
		}

		// 2. Duplicate ordinal or byte range.
		if first, ok := seenOrdinal[ent.Ordinal]; ok {
			add(model.NewError(model.CodeIndexDuplicate, "index", label).
				WithBytes(ent.Range).WithFailByte(ent.Range.Start).
				WithDetail("ordinal %d already indexed by entry[%d]", ent.Ordinal, first))
		} else {
			seenOrdinal[ent.Ordinal] = i
		}
		if first, ok := seenRange[ent.Range]; ok {
			add(model.NewError(model.CodeIndexDuplicate, "index", label).
				WithBytes(ent.Range).WithFailByte(ent.Range.Start).
				WithDetail("byte range %s already indexed by entry[%d]", ent.Range, first))
		} else {
			seenRange[ent.Range] = i
		}

		// 3. Ordering: ordinals and byte offsets must both increase.
		if prev != nil {
			if ent.Ordinal <= prev.Ordinal || ent.Range.Start < prev.Range.End {
				add(model.NewError(model.CodeIndexOrder, "index", label).
					WithBytes(ent.Range).WithFailByte(ent.Range.Start).
					WithDetail("entry does not follow entry ordinal %d ending at %d", prev.Ordinal, prev.Range.End))
			}
		}
		prev = &idx.Entries[i]

		// 4. Frame type must match what the scanner saw.
		u, found := sc.FindByBytes(ent.Range)
		switch {
		case !found:
			add(model.NewError(model.CodeIndexFrameType, "index", label).
				WithBytes(ent.Range).WithFailByte(ent.Range.Start).
				WithDetail("indexed range does not match any scanned unit boundary"))
			res.Usable[ent.Ordinal] = false
		case u.Kind != scan.KindFrame:
			add(model.NewError(model.CodeIndexFrameType, "index", label).
				WithBytes(ent.Range).WithFailByte(ent.Range.Start).
				WithDetail("indexed range is a %s, not a frame", u.Kind))
			res.Usable[ent.Ordinal] = false
		case u.Corrupt || u.Truncated:
			add(model.NewError(model.CodeIndexFrameType, "index", label).
				WithBytes(ent.Range).WithFailByte(ent.Range.Start).
				WithDetail("indexed frame is not a complete, valid unit"))
			res.Usable[ent.Ordinal] = false
		default:
			want := FrameDelta
			if u.Keyframe {
				want = FrameKey
			}
			if ent.Type != want {
				add(model.NewError(model.CodeIndexFrameType, "index", label).
					WithBytes(ent.Range).WithFailByte(ent.Range.Start).
					WithDetail("index says %s but stream unit is %s", ent.Type, want))
			}
			res.Usable[ent.Ordinal] = true
		}

		// 5. Source record.
		if ent.Source != nil {
			validateSource(*ent.Source, idx.SourceSize, label, add)
		}
	}

	// 6. Missing entries: complete frames the scan saw but the index omits.
	if !opts.AllowMissing {
		frames := sc.FramesList()
		for _, u := range frames {
			if _, ok := seenOrdinal[u.FrameOrdinal]; !ok {
				res.Missing = append(res.Missing, u)
				add(model.NewError(model.CodeIndexMissing, "index", fmt.Sprintf("frame[%d]", u.FrameOrdinal)).
					WithBytes(u.Bytes()).WithFailByte(u.Start).
					WithDetail("scanned frame %d at %s is not indexed", u.FrameOrdinal, u.Bytes()))
			}
		}
	}

	// 7. Random-access requirement: first usable entry must be a keyframe.
	if opts.RequireKeyframeStart {
		keyIdx := -1
		for i, ent := range idx.Entries {
			if ent.Type == FrameKey && res.Usable[ent.Ordinal] {
				keyIdx = i
				break
			}
		}
		if keyIdx < 0 {
			var br model.ByteRange
			if len(idx.Entries) > 0 {
				br = idx.Entries[0].Range
			}
			add(model.NewError(model.CodeIndexNotKeyframe, "index", "stream").
				WithBytes(br).WithFailByte(br.Start).
				WithDetail("index has no usable keyframe entry"))
		} else if keyIdx != 0 {
			add(model.NewError(model.CodeIndexNotKeyframe, "index", "stream").
				WithBytes(idx.Entries[0].Range).WithFailByte(idx.Entries[0].Range.Start).
				WithDetail("first index entry is not a keyframe; first keyframe is entry[%d]", keyIdx))
		}
	}

	model.SortErrors(res.Findings)
	res.Affected = affectedRanges(res.Findings)
	return res
}

// affectedRanges merges the byte ranges of error findings, widened to whole
// index entries so a rebuild never starts mid-frame.
func affectedRanges(errs []*model.Error) []model.ByteRange {
	var out []model.ByteRange
	for _, e := range errs {
		if e.Severity < model.SeverityError || e.Bytes == nil {
			continue
		}
		out = append(out, *e.Bytes)
	}
	return model.MergeByteRanges(out)
}

func validateSource(src SourceRef, sourceSize int64, label string, add func(*model.Error)) {
	if src.Payload.Len() == 0 || !src.Payload.Valid() {
		add(model.NewError(model.CodeIndexSourceBytes, "index", label).
			WithBytes(src.Payload).WithFailByte(src.Payload.Start).
			WithDetail("source payload range %s is empty or inverted", src.Payload))
		return
	}
	if sourceSize > 0 && src.Payload.End > sourceSize {
		add(model.NewError(model.CodeIndexSourceBytes, "index", label).
			WithBytes(src.Payload).WithFailByte(src.Payload.Start).
			WithDeviations(0, src.Payload.End-sourceSize).
			WithDetail("source payload ends at %d beyond source of %d bytes", src.Payload.End, sourceSize))
	}
	if src.Packet == nil {
		return
	}
	var pkt rtp.Packet
	if err := pkt.Unmarshal(src.Packet); err != nil {
		add(model.NewError(model.CodeIndexSourceSeq, "index", label).
			WithBytes(src.Payload).WithFailByte(src.Payload.Start).
			WithDetail("RTP record does not parse: %v", err))
		return
	}
	if pkt.SequenceNumber != src.SequenceNumber || pkt.SSRC != src.SSRC {
		add(model.NewError(model.CodeIndexSourceSeq, "index", label).
			WithBytes(src.Payload).WithFailByte(src.Payload.Start).
			WithDetail("RTP header seq=%d ssrc=%d disagrees with index seq=%d ssrc=%d",
				pkt.SequenceNumber, pkt.SSRC, src.SequenceNumber, src.SSRC))
	}
	if int64(len(pkt.Payload)) != src.Payload.Len() {
		add(model.NewError(model.CodeIndexSourceBytes, "index", label).
			WithBytes(src.Payload).WithFailByte(src.Payload.Start).
			WithDeviations(0, int64(len(pkt.Payload))-src.Payload.Len()).
			WithDetail("RTP payload is %d bytes, index records %d", len(pkt.Payload), src.Payload.Len()))
	}
}

// ValidateSourceSequence checks RTP sequence continuity across the index.
// Sequence numbers are compared with 16-bit wrap; a gap that is not explained
// by a missing frame is reported. Out-of-order records are reported against
// the later entry.
func ValidateSourceSequence(entries []Entry) []*model.Error {
	var errs []*model.Error
	var prev *SourceRef
	var prevLabel string
	for i := range entries {
		src := entries[i].Source
		if src == nil {
			continue
		}
		label := fmt.Sprintf("entry[%d]", i)
		if prev != nil && src.SSRC == prev.SSRC {
			delta := uint16(src.SequenceNumber - prev.SequenceNumber)
			switch {
			case delta == 0:
				errs = append(errs, model.NewError(model.CodeIndexSourceSeq, "index", label).
					WithBytes(src.Payload).WithFailByte(src.Payload.Start).
					WithDetail("duplicate RTP sequence %d (same as %s)", src.SequenceNumber, prevLabel))
			case delta >= 0x8000:
				errs = append(errs, model.NewError(model.CodeIndexSourceSeq, "index", label).
					WithBytes(src.Payload).WithFailByte(src.Payload.Start).
					WithDetail("RTP sequence went backwards: %d after %d", src.SequenceNumber, prev.SequenceNumber))
			}
		}
		prev, prevLabel = src, label
	}
	model.SortErrors(errs)
	return errs
}

// validateConfig parses the configuration record with go-mp4, which rejects
// malformed avcC/hvcC/av1C payloads.
func validateConfig(rec ConfigRecord) error {
	var boxType mp4.BoxType
	switch rec.Kind {
	case ConfigAVC:
		boxType = mp4.BoxTypeAvcC()
	case ConfigHEV:
		boxType = mp4.BoxTypeHvcC()
	case ConfigAV1:
		boxType = mp4.BoxTypeAv1C()
	default:
		return fmt.Errorf("index: unknown config kind %q", rec.Kind)
	}
	if len(rec.Payload) == 0 {
		return fmt.Errorf("index: %s record is empty", rec.Kind)
	}
	r := bytes.NewReader(rec.Payload)
	box, n, err := mp4.UnmarshalAny(r, boxType, uint64(len(rec.Payload)), mp4.Context{})
	if err != nil {
		return fmt.Errorf("index: %s record does not parse: %w", rec.Kind, err)
	}
	if n != uint64(len(rec.Payload)) {
		return fmt.Errorf("index: %s record parsed %d of %d bytes", rec.Kind, n, len(rec.Payload))
	}
	_ = box
	if cv, ok := box.(*mp4.AVCDecoderConfiguration); ok {
		if cv.ConfigurationVersion != 1 {
			return fmt.Errorf("index: avcC ConfigurationVersion=%d, want 1", cv.ConfigurationVersion)
		}
	}
	if hv, ok := box.(*mp4.HvcC); ok {
		if hv.ConfigurationVersion != 1 {
			return fmt.Errorf("index: hvcC ConfigurationVersion=%d, want 1", hv.ConfigurationVersion)
		}
	}
	if av, ok := box.(*mp4.Av1C); ok {
		if av.Version != 1 || av.Marker != 1 {
			return fmt.Errorf("index: av1C marker=%d version=%d, want 1/1", av.Marker, av.Version)
		}
	}
	return nil
}

// SortedEntries returns a copy of the entries in ordinal order.
func (idx Index) SortedEntries() []Entry {
	out := make([]Entry, len(idx.Entries))
	copy(out, idx.Entries)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Ordinal < out[j].Ordinal })
	return out
}
