package scan

import (
	"errors"
	"fmt"
	"os"

	"github.com/abema/go-mp4"

	"avpipe/internal/model"
)

// mediaParse is the raw parse result before clock mapping.
type mediaParse struct {
	Kind         string
	Samples      []Sample
	TruncatedAt  []int
	BadOffsets   []model.Issue
	ElstSegments int
}

// parseMedia walks the fragmented MP4, matching every trun entry with its
// enclosing tfdt base time and its measured payload bounds inside the mdat.
func parseMedia(path string, trackID int, timescale uint32, maxSamples int) (*mediaParse, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, model.NewError("scan", model.CodeOffsetOutOfRange, "open media: %v", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("scan: stat media: %w", err)
	}
	fileSize := st.Size()

	out := &mediaParse{Kind: "video"}
	type runEntry struct {
		size int
		dur  uint32
	}
	var pending []runEntry
	var baseTS uint64
	sampleIndex := 0

	_, err = mp4.ReadBoxStructure(f, func(h *mp4.ReadHandle) (interface{}, error) {
		switch h.BoxInfo.Type {
		case mp4.BoxTypeMoof():
			pending = nil
			_, err := h.Expand()
			return nil, err
		case mp4.BoxTypeTfdt():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, err
			}
			baseTS = box.(*mp4.Tfdt).GetBaseMediaDecodeTime()
		case mp4.BoxTypeTrun():
			box, _, err := h.ReadPayload()
			if err != nil {
				out.BadOffsets = append(out.BadOffsets, model.Issue{
					Code: model.CodeOffsetOutOfRange, Track: trackID,
					Offset: int64(h.BoxInfo.Offset), Message: "unreadable trun payload",
				})
				return nil, nil
			}
			trun := box.(*mp4.Trun)
			entries := make([]runEntry, 0, len(trun.Entries))
			for i := range trun.Entries {
				entries = append(entries, runEntry{size: int(trun.Entries[i].SampleSize), dur: trun.Entries[i].SampleDuration})
			}
			pending = entries
		case mp4.BoxTypeMdat():
			if len(pending) == 0 {
				return nil, nil
			}
			payloadStart := int64(h.BoxInfo.Offset + h.BoxInfo.HeaderSize)
			payloadEnd := int64(h.BoxInfo.Offset + h.BoxInfo.Size)
			if payloadEnd > fileSize {
				out.BadOffsets = append(out.BadOffsets, model.Issue{
					Code: model.CodeTruncatedSample, Track: trackID, Offset: int64(h.BoxInfo.Offset),
					Recoverable: true, Message: "mdat header extends past end of file",
				})
			}
			avail := payloadEnd - payloadStart
			if avail < 0 {
				avail = 0
			}
			cursor := payloadStart
			remaining := avail
			for _, re := range pending {
				if len(out.Samples) >= maxSamples {
					return nil, model.NewError("scan", model.CodeIndexLimit,
						"track %d exceeds per-track sample limit %d", trackID, maxSamples)
				}
				s := Sample{
					Track: trackID, Index: sampleIndex, Timescale: timescale,
					RawTicks: int64(baseTS), DurationTicks: re.dur, InputOffset: cursor, Size: re.size,
				}
				baseTS += uint64(re.dur)
				s.AvailSize = re.size
				if int64(re.size) > remaining || cursor+int64(re.size) > fileSize {
					s.Truncated = true
					if remaining > 0 {
						s.AvailSize = int(remaining)
					} else {
						s.AvailSize = 0
					}
					out.TruncatedAt = append(out.TruncatedAt, s.Index)
					out.BadOffsets = append(out.BadOffsets, model.Issue{
						Code: model.CodeTruncatedSample, Track: trackID, Offset: s.InputOffset,
						RawNS: int64(baseTS), Recoverable: true,
						Message: fmt.Sprintf("sample %d declares %d bytes but only %d remain", s.Index, re.size, remaining),
					})
					cursor += remaining
					remaining = 0
				} else {
					cursor += int64(re.size)
					remaining -= int64(re.size)
				}
				out.Samples = append(out.Samples, s)
				sampleIndex++
			}
			pending = nil
		case mp4.BoxTypeElst():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, nil
			}
			out.ElstSegments = len(box.(*mp4.Elst).Entries)
		case mp4.BoxTypeHdlr():
			box, _, err := h.ReadPayload()
			if err != nil {
				return nil, nil
			}
			if string(box.(*mp4.Hdlr).HandlerType[:]) == "soun" {
				out.Kind = "audio"
			}
			return nil, nil
		case mp4.BoxTypeMoov(), mp4.BoxTypeTrak(), mp4.BoxTypeMdia(), mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeTraf(), mp4.BoxTypeEdts():
			_, err := h.Expand()
			return nil, err
		}
		return nil, nil
	})
	if err != nil {
		var target *model.Error
		if errors.As(err, &target) && target.Code != "" {
			return nil, err
		}
		return nil, model.NewError("scan", model.CodeOffsetOutOfRange, "track %d: parse media: %v", trackID, err)
	}
	return out, nil
}
