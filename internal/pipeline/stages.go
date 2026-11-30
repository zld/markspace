package pipeline

import (
	"encoding/json"

	"rtpregress/internal/fault"
	"rtpregress/internal/frames"
	"rtpregress/internal/mp4"
	"rtpregress/internal/rtptrace"
)

// parseStage validates MP4 boxes, track tables and the frame manifest, and
// cross-checks manifest frames against the track sample table.
func (r *runner) parseStage(videoPath, manifestPath string, videoBytes []byte) ([]byte, error) {
	if _, err := mp4.WalkBoxes(videoPath); err != nil {
		return nil, err
	}
	tracks, err := mp4.ParseTracks(videoPath)
	if err != nil {
		return nil, err
	}
	if len(tracks) == 0 {
		return nil, fault.New(fault.CodeManifest, "parse", videoPath, 0, "no tracks found")
	}
	m, err := frames.Load(manifestPath, int64(len(videoBytes)))
	if err != nil {
		return nil, err
	}
	tr := tracks[0]
	if m.TrackID != tr.ID {
		return nil, fault.New(fault.CodeManifest, "parse", manifestPath, 0,
			"manifest track %d, mp4 track %d", m.TrackID, tr.ID)
	}
	if m.Timebase.Num != 1 || uint64(m.Timebase.Den) != uint64(tr.Timescale) {
		return nil, fault.New(fault.CodeTimebase, "parse", manifestPath, -1,
			"manifest timebase %d/%d, track timescale %d",
			m.Timebase.Num, m.Timebase.Den, tr.Timescale).WithTrack(tr.ID)
	}
	if len(m.Frames) != len(tr.Samples) {
		return nil, fault.New(fault.CodeManifest, "parse", manifestPath, 0,
			"manifest has %d frames, track has %d samples", len(m.Frames), len(tr.Samples))
	}
	for i, f := range m.Frames {
		s := tr.Samples[i]
		if f.Offset != s.Offset || f.Length != s.Size {
			return nil, fault.New(fault.CodeManifest, "parse", videoPath, s.Offset,
				"frame %d manifest extent [%d,%d) != sample extent [%d,%d)",
				i, f.Offset, f.Offset+int64(f.Length), s.Offset, s.Offset+int64(s.Size)).
				WithRange(s.Offset, s.Offset+int64(s.Size)).WithTrack(tr.ID)
		}
	}
	return json.Marshal(parseOut{Manifest: *m, TrackID: tr.ID, Samples: len(tr.Samples)})
}

// reassembleStage parses the RTP trace and reassembles frames.
func (r *runner) reassembleStage(tracePath string) ([]byte, error) {
	recs, err := rtptrace.ReadTrace(tracePath)
	if err != nil {
		return nil, err
	}
	out, err := rtptrace.Process(tracePath, recs, rtptrace.DefaultWindow)
	if err != nil {
		return nil, err
	}
	var ro reassembleOut
	ro.Stats = out.Stats
	ro.Isolated = out.Isolated
	for _, f := range out.Frames {
		ro.Frames = append(ro.Frames, struct {
			Index uint32 `json:"index"`
			Data  []byte `json:"data"`
		}{Index: f.Index, Data: f.Data})
	}
	return json.Marshal(ro)
}
