package segment

import (
	"bytes"
	"io"

	"github.com/abema/go-mp4"

	"mediarepair/internal/model"
)

// fmp4State accumulates track timing while walking boxes.
type fmp4State struct {
	path      string
	trackID   string
	timescale uint32
	td        *TrackData
	// current moof/traf context
	tfdt    uint64
	hasTfdt bool
	moofOff uint64
}

// ParseFMP4 extracts sample DTS/PTS from a CMAF/fMP4 segment using the
// mdhd timescale, tfdt base decode time and trun entries.
func ParseFMP4(path, trackID string) (*TrackData, error) {
	data, err := readSegment(path)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: "empty segment"}
	}
	st := &fmp4State{
		path: path, trackID: trackID,
		td: &TrackData{TrackID: trackID, Source: path},
	}
	r := bytes.NewReader(data)
	if err := st.walk(r, uint64(len(data))); err != nil {
		return nil, err
	}
	if st.td.Base.Den == 0 {
		return nil, &model.Error{Stage: model.StageParse, File: path, Track: trackID, Reason: "no mdhd timescale found"}
	}
	if len(st.td.Samples) == 0 {
		return nil, &model.Error{Stage: model.StageParse, File: path, Track: trackID, Reason: "no samples found"}
	}
	return st.td, nil
}

// walk reads boxes until end (absolute offset), recursing into containers.
func (st *fmp4State) walk(r *bytes.Reader, end uint64) error {
	for {
		pos, _ := r.Seek(0, io.SeekCurrent)
		if uint64(pos) >= end {
			return nil
		}
		bi, err := mp4.ReadBoxInfo(r)
		if err != nil {
			if err == io.EOF && uint64(pos) == end {
				return nil
			}
			return &model.Error{Stage: model.StageParse, File: st.path, Track: st.trackID,
				Offset: pos, Reason: "truncated or invalid box header", Err: err}
		}
		if bi.Size < bi.HeaderSize || bi.Offset+bi.Size > end {
			return &model.Error{Stage: model.StageParse, File: st.path, Track: st.trackID,
				Offset: int64(bi.Offset), Reason: "truncated box: size exceeds containing box or file"}
		}
		switch bi.Type {
		case mp4.BoxTypeMoov(), mp4.BoxTypeTrak(), mp4.BoxTypeMdia(),
			mp4.BoxTypeMinf(), mp4.BoxTypeStbl(), mp4.BoxTypeTraf():
			if err := st.walk(r, bi.Offset+bi.Size); err != nil {
				return err
			}
		case mp4.BoxTypeMoof():
			st.moofOff = bi.Offset
			st.hasTfdt = false
			if err := st.walk(r, bi.Offset+bi.Size); err != nil {
				return err
			}
		case mp4.BoxTypeMdhd():
			var mdhd mp4.Mdhd
			if _, err := mp4.Unmarshal(r, bi.Size-bi.HeaderSize, &mdhd, mp4.Context{}); err != nil {
				return st.boxErr(bi, "bad mdhd", err)
			}
			if mdhd.Timescale == 0 {
				return &model.Error{Stage: model.StageParse, File: st.path, Track: st.trackID,
					Offset: int64(bi.Offset), Reason: "invalid timebase: mdhd timescale is zero"}
			}
			st.timescale = mdhd.Timescale
			st.td.Base = model.Timebase{Num: 1, Den: int64(mdhd.Timescale)}
		case mp4.BoxTypeTfdt():
			var tfdt mp4.Tfdt
			if _, err := mp4.Unmarshal(r, bi.Size-bi.HeaderSize, &tfdt, mp4.Context{}); err != nil {
				return st.boxErr(bi, "bad tfdt", err)
			}
			st.tfdt = tfdt.GetBaseMediaDecodeTime()
			st.hasTfdt = true
		case mp4.BoxTypeTrun():
			var trun mp4.Trun
			if _, err := mp4.Unmarshal(r, bi.Size-bi.HeaderSize, &trun, mp4.Context{}); err != nil {
				return st.boxErr(bi, "bad trun", err)
			}
			if err := st.applyTrun(&trun, bi); err != nil {
				return err
			}
		default:
			if _, err := r.Seek(int64(bi.Size-bi.HeaderSize), io.SeekCurrent); err != nil {
				return st.boxErr(bi, "seek failed", err)
			}
		}
	}
}

func (st *fmp4State) boxErr(bi *mp4.BoxInfo, reason string, err error) error {
	return &model.Error{Stage: model.StageParse, File: st.path, Track: st.trackID,
		Offset: int64(bi.Offset), Reason: reason, Err: err}
}

// applyTrun converts trun entries into samples using the current tfdt.
func (st *fmp4State) applyTrun(trun *mp4.Trun, bi *mp4.BoxInfo) error {
	if !st.hasTfdt {
		return &model.Error{Stage: model.StageParse, File: st.path, Track: st.trackID,
			Offset: int64(bi.Offset), Reason: "trun without preceding tfdt"}
	}
	if !trun.CheckFlag(0x000100) { // sample-duration-present
		return &model.Error{Stage: model.StageParse, File: st.path, Track: st.trackID,
			Offset: int64(bi.Offset), Reason: "trun without sample durations not supported"}
	}
	dts := int64(st.tfdt)
	for i := range trun.Entries {
		e := &trun.Entries[i]
		cts := trun.GetSampleCompositionTimeOffset(i)
		st.td.Samples = append(st.td.Samples, Sample{
			DTS:      model.Instant{Ticks: dts, Base: st.td.Base},
			PTS:      model.Instant{Ticks: dts + cts, Base: st.td.Base},
			Position: int64(st.moofOff),
			Index:    len(st.td.Samples),
		})
		dts += int64(e.SampleDuration)
	}
	return nil
}
