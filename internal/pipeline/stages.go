package pipeline

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"mediarepair/internal/manifest"
	"mediarepair/internal/model"
	"mediarepair/internal/segment"
	"mediarepair/internal/timeline"
)

// instantJSON is the wire form of model.Instant.
type instantJSON struct {
	Ticks int64 `json:"ticks"`
	Num   int64 `json:"num"`
	Den   int64 `json:"den"`
}

func toJSON(i model.Instant) instantJSON {
	return instantJSON{Ticks: i.Ticks, Num: i.Base.Num, Den: i.Base.Den}
}

func fromJSON(j instantJSON) model.Instant {
	return model.Instant{Ticks: j.Ticks, Base: model.Timebase{Num: j.Num, Den: j.Den}}
}

// ParseOutput is the parse-stage artifact.
type ParseOutput struct {
	Manifest *manifest.Playlist  `json:"manifest"`
	Tracks   []segment.TrackData `json:"tracks"`
}

// RepairJSON is the wire form of one repair record.
type RepairJSON struct {
	TrackID  string      `json:"track_id"`
	Kind     string      `json:"kind"`
	Position int64       `json:"position"`
	Original instantJSON `json:"original"`
	Repaired instantJSON `json:"repaired"`
	Offset   instantJSON `json:"offset"`
}

// RepairedTrackJSON is the wire form of a repaired track.
type RepairedTrackJSON struct {
	TrackID string               `json:"track_id"`
	Source  string               `json:"source"`
	Base    instantJSON          `json:"base"`
	Samples []RepairedSampleJSON `json:"samples"`
}

// RepairedSampleJSON keeps raw and repaired values.
type RepairedSampleJSON struct {
	RawDTS   instantJSON `json:"raw_dts"`
	RawPTS   instantJSON `json:"raw_pts"`
	DTS      instantJSON `json:"dts"`
	PTS      instantJSON `json:"pts"`
	Position int64       `json:"position"`
	Index    int         `json:"index"`
}

// TransformOutput is the transform-stage artifact.
type TransformOutput struct {
	Tracks       []RepairedTrackJSON `json:"tracks"`
	Repairs      []RepairJSON        `json:"repairs"`
	Jumps        int                 `json:"jumps"`
	Unverifiable []string            `json:"unverifiable"`
}

// FinalManifest is the committed output manifest.
type FinalManifest struct {
	Source   string         `json:"source"`
	Segments []FinalSegment `json:"segments"`
	Repairs  []RepairJSON   `json:"repairs"`
}

// FinalSegment is one committed segment entry.
type FinalSegment struct {
	TrackID string      `json:"track_id"`
	Source  string      `json:"source"`
	Start   instantJSON `json:"start"`
	End     instantJSON `json:"end"`
}

// MediaStages returns the four concrete stage functions.
func MediaStages(jumpThreshold model.Instant) map[model.Stage]StageFunc {
	return map[model.Stage]StageFunc{
		model.StageParse:     parseStage,
		model.StageTransform: transformStage(jumpThreshold),
		model.StageValidate:  validateStage,
		model.StageCommit:    commitStage,
	}
}

// parseStage parses the manifest and all referenced segments.
func parseStage(ctx *Context) ([]byte, error) {
	pl, err := manifest.Parse(ctx.Root, ctx.ManifestPath)
	if err != nil {
		return nil, err
	}
	out := ParseOutput{Manifest: pl}
	for _, ref := range pl.Segments {
		trackID := ref.Track
		if trackID == "" {
			trackID = "main"
		}
		trackID = fmt.Sprintf("%s#%d", trackID, ref.Index)
		td, err := parseSegment(ref.URI, trackID)
		if err != nil {
			return nil, err
		}
		out.Tracks = append(out.Tracks, *td)
	}
	// Optional 32-bit reference clock capture beside the manifest.
	ref := filepath.Join(filepath.Dir(ctx.ManifestPath), "ref.rtp")
	if _, err := os.Stat(ref); err == nil {
		td, err := segment.ParseRTPReference(ref, "refclk")
		if err != nil {
			return nil, err
		}
		out.Tracks = append(out.Tracks, *td)
	}
	return json.Marshal(out)
}

func parseSegment(path, trackID string) (*segment.TrackData, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".ts":
		return segment.ParseTS(path, trackID)
	case ".m4s", ".mp4":
		return segment.ParseFMP4(path, trackID)
	default:
		return nil, &model.Error{Stage: model.StageParse, File: path, Reason: "unsupported segment type"}
	}
}

// transformStage repairs per-representation timelines.
func transformStage(jumpThreshold model.Instant) StageFunc {
	return func(ctx *Context) ([]byte, error) {
		var po ParseOutput
		if err := json.Unmarshal(ctx.Input, &po); err != nil {
			return nil, &model.Error{Stage: model.StageTransform, Reason: "corrupt parse artifact", Err: err}
		}
		// Group segment tracks by representation, in manifest order.
		repOf := map[int]string{}
		declaredOf := map[int]model.Instant{}
		var reps []string
		for _, ref := range po.Manifest.Segments {
			r := ref.Track
			if r == "" {
				r = "main"
			}
			repOf[ref.Index] = r
			declaredOf[ref.Index] = ref.Duration
			if !contains(reps, r) {
				reps = append(reps, r)
			}
		}
		segIdx := map[string]int{} // trackID -> manifest index
		for _, ref := range po.Manifest.Segments {
			r := ref.Track
			if r == "" {
				r = "main"
			}
			segIdx[fmt.Sprintf("%s#%d", r, ref.Index)] = ref.Index
		}
		byRep := map[string][]*segment.TrackData{}
		for i := range po.Tracks {
			td := &po.Tracks[i]
			idx, ok := segIdx[td.TrackID]
			if !ok {
				continue // reference clock track: repaired on its own below
			}
			byRep[repOf[idx]] = append(byRep[repOf[idx]], td)
		}
		out := TransformOutput{}
		addReport := func(tracks []timeline.RepairedTrack, rep *timeline.Report) {
			for _, t := range tracks {
				out.Tracks = append(out.Tracks, toRepairedJSON(t))
			}
			for _, r := range rep.Repairs {
				out.Repairs = append(out.Repairs, RepairJSON{
					TrackID: r.TrackID, Kind: r.Kind, Position: r.Position,
					Original: toJSON(r.Original), Repaired: toJSON(r.Repaired), Offset: toJSON(r.Offset),
				})
			}
			out.Jumps += rep.Jumps
			out.Unverifiable = append(out.Unverifiable, rep.Unverifiable...)
		}
		for _, r := range reps {
			segs := byRep[r]
			declared := make([]model.Instant, len(segs))
			for i, td := range segs {
				declared[i] = declaredOf[segIdx[td.TrackID]]
			}
			tracks, rep, err := timeline.RepairTracks(segs, declared, timeline.Options{JumpThreshold: jumpThreshold})
			if err != nil {
				return nil, err
			}
			addReport(tracks, rep)
		}
		// Reference clock track: wrap correction only, no boundary merge.
		for i := range po.Tracks {
			td := &po.Tracks[i]
			if _, ok := segIdx[td.TrackID]; ok {
				continue
			}
			tracks, rep, err := timeline.RepairTracks([]*segment.TrackData{td},
				[]model.Instant{{}}, timeline.Options{JumpThreshold: jumpThreshold})
			if err != nil {
				return nil, err
			}
			addReport(tracks, rep)
		}
		return json.Marshal(out)
	}
}

func toRepairedJSON(t timeline.RepairedTrack) RepairedTrackJSON {
	j := RepairedTrackJSON{TrackID: t.TrackID, Source: t.Source, Base: toJSON(model.Instant{Base: t.Base})}
	for _, s := range t.Samples {
		j.Samples = append(j.Samples, RepairedSampleJSON{
			RawDTS: toJSON(s.RawDTS), RawPTS: toJSON(s.RawPTS),
			DTS: toJSON(s.DTS), PTS: toJSON(s.PTS),
			Position: s.Position, Index: s.Index,
		})
	}
	return j
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
