// Package ingest parses the supported media subset (fMP4 fragments, RTP
// streams and timed-metadata sidecars) into the shared timeline model.
// Parsers are resynchronizing: a corrupt box or cue is recorded with its
// source byte offset and scanning continues at the next recoverable unit.
package ingest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"

	"github.com/abema/go-mp4"

	"streamcheck/timeline"
)

// FragmentFile is one on-disk fMP4 segment plus its placement in the source.
type FragmentFile struct {
	Track      string
	Kind       string
	Path       string
	FileOffset int64 // offset of the fragment within its concatenated source
	Data       []byte
	TimeBase   timeline.Rate
}

// boxHeader is the decoded eight-byte ISOBMFF box header.
type boxHeader struct {
	offset int64
	size   uint64
	hdr    int
	typ    string
}

// knownTopLevel is the resynchronization set used after a truncated box.
var knownTopLevel = map[string]bool{"styp": true, "emsg": true, "moof": true, "mdat": true}

// scanTopLevel walks top-level boxes of one fragment. A header that runs past
// EOF marks the box truncated; after the visitor records it, the scanner
// resynchronizes on the next recognizable box type instead of giving up.
func scanTopLevel(data []byte, base int64, visit func(h boxHeader, payload []byte) bool) {
	pos := 0
	for pos+8 <= len(data) {
		size := uint64(binary.BigEndian.Uint32(data[pos:]))
		typ := string(data[pos+4 : pos+8])
		hdr := 8
		if size == 1 {
			if pos+16 > len(data) {
				return
			}
			size = binary.BigEndian.Uint64(data[pos+8:])
			hdr = 16
		} else if size == 0 {
			size = uint64(len(data) - pos)
		}
		h := boxHeader{offset: base + int64(pos), size: size, hdr: hdr, typ: typ}
		end := pos + int(size)
		if end > len(data) {
			// Truncated box: deliver the remainder then resynchronize. The
			// search starts at the truncated box's own position because the
			// following intact box may begin immediately after its header.
			visit(h, data[pos+hdr:])
			next := resync(data, pos)
			if next < 0 {
				return
			}
			pos = next
			continue
		}
		if !visit(h, data[pos+hdr:end]) {
			return
		}
		pos = end
	}
}

// resync finds the next recognizable top-level box header after from.
func resync(data []byte, from int) int {
	for i := from; i+8 <= len(data); i++ {
		typ := string(data[i+4 : i+8])
		if !knownTopLevel[typ] {
			continue
		}
		size := int(binary.BigEndian.Uint32(data[i:]))
		if size >= 8 && i+size <= len(data) {
			return i
		}
	}
	return -1
}

// ParseFragment parses one fragment file into a MediaFragment. Recoverable
// box errors are appended to bag; a truncated emsg therefore never prevents
// the following moof/mdat from being parsed.
func ParseFragment(f FragmentFile, bag *timeline.ErrorBag) *timeline.MediaFragment {
	out := &timeline.MediaFragment{
		Track:      f.Track,
		Kind:       f.Kind,
		FileOffset: f.FileOffset,
	}
	var moofBox *boxHeader
	var mdatPayload []byte
	var mdatOffset int64

	scanTopLevel(f.Data, f.FileOffset, func(h boxHeader, payload []byte) bool {
		switch h.typ {
		case "styp":
			// nothing to extract
		case "emsg":
			if int(h.size) > len(f.Data)-int(h.offset-f.FileOffset) {
				bag.Add(timeline.NewError(f.Track, timeline.StageParse, "emsg", h.offset, true,
					"truncated emsg box: declared size %d exceeds fragment", h.size))
				return true
			}
			ev, err := parseEmsg(f.Track, h, payload)
			if err != nil {
				bag.Add(timeline.NewError(f.Track, timeline.StageParse, "emsg", h.offset, true,
					"emsg payload invalid: %v", err))
			} else {
				out.Events = append(out.Events, ev)
			}
		case "moof":
			moofBox = &h
		case "mdat":
			mdatPayload = payload
			mdatOffset = h.offset + int64(h.hdr)
		default:
			// unknown top-level box: skip but keep scanning
		}
		return true
	})

	if moofBox == nil {
		bag.Add(timeline.NewError(f.Track, timeline.StageParse, "moof", f.FileOffset, false,
			"no recoverable moof box in fragment"))
		return out
	}
	if err := fillMoof(f, out, *moofBox, mdatPayload, mdatOffset, bag); err != nil {
		bag.Add(timeline.NewError(f.Track, timeline.StageParse, "moof", moofBox.offset, false,
			"moof parsing failed: %v", err))
	}
	return out
}

// parseEmsg decodes a version-0 emsg payload with go-mp4 and maps it onto the
// common clock. The payload slice excludes the 8-byte box header; a synthetic
// container is built only to satisfy the in-memory unmarshaler.
func parseEmsg(track string, h boxHeader, payload []byte) (timeline.TimedEvent, error) {
	// UnmarshalAny reads the payload from the reader's current position, so
	// hand it a reader positioned directly at the payload (past the 8-byte
	// box header) and declare the payload size only.
	seeker := bytes.NewReader(payload)
	box, _, err := mp4.UnmarshalAny(seeker, mp4.BoxTypeEmsg(), uint64(len(payload)), mp4.Context{})
	if err != nil {
		return timeline.TimedEvent{}, err
	}
	em, ok := box.(*mp4.Emsg)
	if !ok {
		return timeline.TimedEvent{}, fmt.Errorf("unexpected emsg payload type %T", box)
	}
	tb := timeline.Rate{Num: uint64(em.Timescale), Den: 1}
	start := timeline.Ticks{Value: int64(em.PresentationTimeDelta), TimeBase: tb}
	common, _ := start.ToCommonRounded()
	return timeline.TimedEvent{
		Kind:       timeline.KindEmsg,
		ID:         fmt.Sprintf("emsg-%d", em.Id),
		RawOffset:  h.offset,
		StartTime:  start,
		CommonTime: common,
		Payload:    append([]byte(nil), em.MessageData...),
		InBounds:   true,
	}, nil
}

// fillMoof extracts tfdt/trun via go-mp4 and assembles raw samples using the
// contiguous mdat payload.
func fillMoof(f FragmentFile, out *timeline.MediaFragment, moof boxHeader, mdat []byte, mdatOffset int64, bag *timeline.ErrorBag) error {
	start := int(moof.offset - f.FileOffset)
	seeker := bytes.NewReader(f.Data)
	if _, err := seeker.Seek(int64(start), io.SeekStart); err != nil {
		return err
	}
	parent := &mp4.BoxInfo{Offset: uint64(moof.offset), Size: moof.size, HeaderSize: uint64(moof.hdr), Type: mp4.BoxTypeMoof()}
	tfdts, err := mp4.ExtractBoxWithPayload(seeker, parent,
		mp4.BoxPath{mp4.BoxTypeTraf(), mp4.BoxTypeTfdt()})
	if err != nil {
		return err
	}
	truns, err := mp4.ExtractBoxWithPayload(seeker, parent,
		mp4.BoxPath{mp4.BoxTypeTraf(), mp4.BoxTypeTrun()})
	if err != nil {
		return err
	}
	if len(tfdts) == 0 || len(truns) == 0 {
		return fmt.Errorf("moof missing tfdt or trun")
	}
	baseDecode := tfdts[0].Payload.(*mp4.Tfdt).GetBaseMediaDecodeTime()
	out.BaseDecode = timeline.Ticks{Value: int64(baseDecode), TimeBase: f.TimeBase}
	commonBase, _ := out.BaseDecode.ToCommonRounded()
	out.CommonStart = commonBase

	cursor := 0
	running := int64(0)
	idx := 0
	for _, item := range truns {
		trun := item.Payload.(*mp4.Trun)
		for _, e := range trun.Entries {
			size := int(e.SampleSize)
			if cursor+size > len(mdat) {
				bag.Add(timeline.NewError(f.Track, timeline.StageParse, "mdat",
					mdatOffset+int64(cursor), true,
					"sample %d declared size %d exceeds mdat", idx, size))
				return nil
			}
			dt := timeline.Ticks{Value: int64(baseDecode) + running, TimeBase: f.TimeBase}
			ct, _ := dt.ToCommonRounded()
			dur := timeline.Ticks{Value: int64(e.SampleDuration), TimeBase: f.TimeBase}
			out.Samples = append(out.Samples, timeline.RawSample{
				Index:      idx,
				Keyframe:   e.SampleFlags&0x10000 == 0,
				RawOffset:  mdatOffset + int64(cursor),
				Payload:    append([]byte(nil), mdat[cursor:cursor+size]...),
				Duration:   dur,
				DecodeTime: dt,
				CommonTime: ct,
			})
			running += int64(e.SampleDuration)
			cursor += size
			idx++
		}
	}
	if len(out.Samples) > 0 {
		last := out.Samples[len(out.Samples)-1]
		endTicks := timeline.Ticks{Value: last.DecodeTime.Value + last.Duration.Value, TimeBase: f.TimeBase}
		out.CommonEnd, _ = endTicks.ToCommonRounded()
	}
	out.Index = int(moof.offset) // stable deterministic index when file order is fixed
	return nil
}
