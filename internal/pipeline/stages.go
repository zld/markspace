package pipeline

import (
	"encoding/json"
	"os"

	"rtpregress/internal/cache"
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

// verifyStage checks every manifest frame digest against the MP4 bytes and
// every reassembled frame digest against the manifest. Results are cached by
// content digest; provenance mismatches force recomputation.
func (r *runner) verifyStage(videoPath string, po *parseOut, ro *reassembleOut, inputDigest string) ([]byte, error) {
	prov := cache.Provenance{
		SourceID:    r.opts.InputDir,
		InputDigest: inputDigest,
		Params:      "verify/v1",
	}
	cacheKey := digest([]byte("verify-cache"), []byte(inputDigest))
	if r.cache != nil {
		if blob, ok := r.cache.Get(cacheKey, prov); ok {
			return blob, nil
		}
	}
	blob, err := r.computeVerify(videoPath, po, ro)
	if err != nil {
		return nil, err
	}
	if r.cache != nil {
		if err := r.cache.Put(cacheKey, blob, prov); err != nil {
			return nil, err
		}
	}
	return blob, nil
}

func (r *runner) computeVerify(videoPath string, po *parseOut, ro *reassembleOut) ([]byte, error) {
	f, err := os.Open(videoPath)
	if err != nil {
		return nil, fault.New(fault.CodeInternal, "verify", videoPath, -1, "open: %v", err)
	}
	defer f.Close()

	var vo verifyOut
	for _, fm := range po.Manifest.Frames {
		buf := make([]byte, fm.Length)
		if _, err := f.ReadAt(buf, fm.Offset); err != nil {
			return nil, fault.New(fault.CodeTruncated, "verify", videoPath, fm.Offset,
				"read frame %d: %v", fm.Index, err)
		}
		if got := frames.DigestOfBytes(buf); got != fm.SHA256 {
			return nil, fault.New(fault.CodeDigest, "verify", videoPath, fm.Offset,
				"frame %d digest %s != manifest %s", fm.Index, got, fm.SHA256).
				WithRange(fm.Offset, fm.Offset+int64(fm.Length))
		}
		vo.Frames = append(vo.Frames, struct {
			Index  uint32 `json:"index"`
			SHA256 string `json:"sha256"`
		}{Index: fm.Index, SHA256: fm.SHA256})
	}
	if len(ro.Frames) != len(po.Manifest.Frames) {
		return nil, fault.New(fault.CodeFragment, "verify", videoPath, -1,
			"reassembled %d frames, manifest has %d (lost frames are never fabricated)",
			len(ro.Frames), len(po.Manifest.Frames))
	}
	for _, rf := range ro.Frames {
		fm := po.Manifest.Frames[rf.Index]
		if got := frames.DigestOfBytes(rf.Data); got != fm.SHA256 {
			return nil, fault.New(fault.CodeDigest, "verify", videoPath, fm.Offset,
				"reassembled frame %d digest %s != manifest %s", rf.Index, got, fm.SHA256)
		}
	}
	return json.Marshal(vo)
}

// emitStage builds the stable final manifest whose digest is the run output.
func (r *runner) emitStage(po *parseOut, ro *reassembleOut) ([]byte, error) {
	out := emitOut{
		Source:   po.Manifest.Source,
		TrackID:  po.TrackID,
		Frames:   po.Manifest.Frames,
		Stats:    ro.Stats,
		Isolated: ro.Isolated,
	}
	return json.MarshalIndent(out, "", "  ")
}
