// Package scan reads the generated media and RTP inputs and builds a
// per-track index. Index files carry the input digest and a completion flag;
// an incomplete index is never reused and a changed digest forces a rescan.
package scan

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"avpipe/internal/model"
)

// DefaultMaxSamples caps the samples kept in memory per track.
const DefaultMaxSamples = 4096

// Options controls a scan.
type Options struct {
	InputDir   string
	MaxSamples int
	Force      bool
}

// Sample is one indexed media sample with its original clock evidence.
type Sample struct {
	Track         int               `json:"track"`
	Index         int               `json:"index"`
	Clock         model.SourceClock `json:"clock"`
	Timescale     uint32            `json:"timescale"`
	RawTicks      int64             `json:"raw_ticks"`
	RawNS         int64             `json:"raw_ns"`
	DurationTicks uint32            `json:"duration_ticks"`
	InputOffset   int64             `json:"input_offset"`
	Size          int               `json:"size"`
	AvailSize     int               `json:"avail_size"`
	Truncated     bool              `json:"truncated,omitempty"`
	RTPSeq        uint16            `json:"rtp_seq"`
	RTPTS         uint32            `json:"rtp_ts"`
	RTPSSRC       uint32            `json:"rtp_ssrc"`
	Key           model.SampleKey   `json:"key"`
}

// Track is the complete index for one input track.
type Track struct {
	ID           int           `json:"id"`
	Kind         string        `json:"kind"`
	Timescale    uint32        `json:"timescale"`
	Media        string        `json:"media"`
	RTP          string        `json:"rtp"`
	MediaBytes   int64         `json:"media_bytes"`
	RTPBytes     int64         `json:"rtp_bytes"`
	Digest       string        `json:"digest"`
	Samples      []Sample      `json:"samples"`
	TruncatedAt  int           `json:"truncated_at"`
	SSRCChanges  []int         `json:"ssrc_changes,omitempty"`
	RTPMismatch  []int         `json:"rtp_mismatch,omitempty"`
	ElstSegments int           `json:"elst_segments"`
	Complete     bool          `json:"complete"`
	Issues       []model.Issue `json:"issues,omitempty"`
}

// Index is the in-memory result for the whole input tree.
type Index struct {
	Version    int        `json:"version"`
	Digest     string     `json:"digest"`
	PlanDigest string     `json:"plan_digest"`
	Plan       model.Plan `json:"plan"`
	Tracks     []Track    `json:"tracks"`
	ScannedAt  string     `json:"scanned_at"`
}

// TrackByID returns the indexed track, or nil.
func (idx *Index) TrackByID(id int) *Track {
	for i := range idx.Tracks {
		if idx.Tracks[i].ID == id {
			return &idx.Tracks[i]
		}
	}
	return nil
}

// Boundaries returns the number of clip points described by the plan.
func (idx *Index) Boundaries() int { return len(idx.Plan.Cuts) }

// SampleCount returns the indexed samples across all tracks.
func (idx *Index) SampleCount() int {
	n := 0
	for _, t := range idx.Tracks {
		n += len(t.Samples)
	}
	return n
}

// Load reads and indexes an input tree, reusing per-track index files only
// when they are complete and their digest still matches the input bytes.
func Load(opt Options) (*Index, error) {
	if opt.MaxSamples <= 0 {
		opt.MaxSamples = DefaultMaxSamples
	}
	planPath := filepath.Join(opt.InputDir, "plan.json")
	planBlob, err := os.ReadFile(planPath)
	if err != nil {
		return nil, model.NewError("scan", model.CodeInvalidTimestamp, "read plan %s: %v", planPath, err)
	}
	var plan model.Plan
	if err := json.Unmarshal(planBlob, &plan); err != nil {
		return nil, model.NewError("scan", model.CodeInvalidTimestamp, "parse plan: %v", err)
	}
	if len(plan.Tracks) == 0 {
		return nil, model.NewError("scan", model.CodeInvalidTimestamp, "plan has no tracks")
	}
	if err := validatePlan(plan); err != nil {
		return nil, err
	}
	planDigest := DigestBytes(planBlob)

	idx := &Index{Version: 1, PlanDigest: planDigest, Plan: plan, ScannedAt: time.Now().UTC().Format(time.RFC3339)}
	indexDir := filepath.Join(opt.InputDir, "index")
	if err := os.MkdirAll(indexDir, 0o755); err != nil {
		return nil, fmt.Errorf("scan: mkdir index: %w", err)
	}

	var trackDigests []string
	for _, pt := range plan.Tracks {
		track, err := loadTrack(opt, indexDir, pt, plan, planDigest)
		if err != nil {
			return nil, err
		}
		idx.Tracks = append(idx.Tracks, track)
		trackDigests = append(trackDigests, track.Digest)
	}
	idx.Digest = DigestStrings(append([]string{planDigest}, trackDigests...)...)
	return idx, nil
}

func validatePlan(plan model.Plan) error {
	seen := map[int]bool{}
	for _, t := range plan.Tracks {
		if t.ID <= 0 {
			return model.NewError("scan", model.CodeInvalidTimestamp, "plan track id %d is not positive", t.ID)
		}
		if seen[t.ID] {
			return model.NewError("scan", model.CodeInvalidTimestamp, "plan repeats track id %d", t.ID)
		}
		seen[t.ID] = true
		if t.Media == "" || t.RTP == "" {
			return model.NewError("scan", model.CodeInvalidTimestamp, "track %d lacks media or rtp file", t.ID)
		}
		if t.TrackSamples() != t.Samples {
			return model.NewError("scan", model.CodeInvalidTimestamp, "track %d edit sum %d != samples %d", t.ID, t.TrackSamples(), t.Samples)
		}
	}
	if plan.Timescale == 0 {
		return model.NewError("scan", model.CodeInvalidTimestamp, "plan timescale is zero")
	}
	return nil
}

func loadTrack(opt Options, indexDir string, pt model.PlanTrack, plan model.Plan, planDigest string) (Track, error) {
	mediaPath := filepath.Join(opt.InputDir, "media", pt.Media)
	rtpPath := filepath.Join(opt.InputDir, "rtp", pt.RTP)
	mediaSize, mediaDigest, err := DigestFile(mediaPath)
	if err != nil {
		return Track{}, model.NewError("scan", model.CodeOffsetOutOfRange, "track %d: %v", pt.ID, err)
	}
	rtpSize, rtpDigest, err := DigestFile(rtpPath)
	if err != nil {
		return Track{}, model.NewError("scan", model.CodeOffsetOutOfRange, "track %d: %v", pt.ID, err)
	}
	digest := DigestStrings(planDigest, mediaDigest, rtpDigest)

	cachePath := filepath.Join(indexDir, fmt.Sprintf("track-%d.json", pt.ID))
	if !opt.Force {
		// Reuse only when complete, digest-matched and within the current cap.
		if cached, ok := readCache(cachePath, digest); ok && cached.Complete && len(cached.Samples) <= opt.MaxSamples {
			return cached, nil
		}
	}
	incomplete := Track{ID: pt.ID, Media: pt.Media, RTP: pt.RTP, MediaBytes: mediaSize, RTPBytes: rtpSize, Digest: digest, Complete: false}
	if err := writeCache(cachePath, incomplete); err != nil {
		return Track{}, err
	}

	parsed, err := parseMedia(mediaPath, pt.ID, plan.Timescale, opt.MaxSamples)
	if err != nil {
		return Track{}, err
	}
	rtp, err := parseRTP(rtpPath, pt.ID, opt.MaxSamples)
	if err != nil {
		return Track{}, err
	}
	track := Track{
		ID: pt.ID, Kind: parsed.Kind, Timescale: plan.Timescale,
		Media: pt.Media, RTP: pt.RTP, MediaBytes: mediaSize, RTPBytes: rtpSize,
		Digest: digest, TruncatedAt: -1, ElstSegments: parsed.ElstSegments,
	}
	if len(parsed.TruncatedAt) > 0 {
		track.TruncatedAt = parsed.TruncatedAt[0]
	}
	for i := range parsed.Samples {
		s := &parsed.Samples[i]
		s.Clock = model.ClockMP4
		if r, ok := rtp.byIndex[s.Index]; ok {
			s.RTPSeq, s.RTPTS, s.RTPSSRC = r.Seq, r.Timestamp, r.SSRC
			// The RTP timestamp is the mobile source clock. When it agrees
			// with the container reading, record RTP as the provenance.
			if int64(r.Timestamp) == s.RawTicks {
				s.Clock = model.ClockRTP
			} else {
				track.RTPMismatch = append(track.RTPMismatch, s.Index)
			}
		} else {
			track.RTPMismatch = append(track.RTPMismatch, s.Index)
		}
		rawNS, err := model.TicksToNS(s.RawTicks, plan.Timescale)
		if err != nil {
			track.Issues = append(track.Issues, model.Issue{
				Code: model.CodeInvalidTimestamp, Track: pt.ID, Offset: s.InputOffset,
				RawNS: s.RawTicks, Recoverable: false, StopTrack: true,
				Message: fmt.Sprintf("sample %d: %v", s.Index, err),
			})
			s.RawNS = -1
			s.Key = model.SampleKey{TrackID: pt.ID, SampleIndex: s.Index, RawNS: -1, InputOffset: s.InputOffset}
			continue
		}
		s.RawNS = rawNS
		s.Key = model.SampleKey{TrackID: pt.ID, SampleIndex: s.Index, RawNS: rawNS, InputOffset: s.InputOffset}
	}
	for i := 1; i < len(parsed.Samples); i++ {
		prev, cur := parsed.Samples[i-1], parsed.Samples[i]
		if prev.RTPSSRC != 0 && cur.RTPSSRC != 0 && prev.RTPSSRC != cur.RTPSSRC {
			track.SSRCChanges = append(track.SSRCChanges, cur.Index)
		}
	}
	track.Samples = parsed.Samples
	for _, bad := range parsed.BadOffsets {
		track.Issues = append(track.Issues, bad)
	}
	track.Complete = true
	if err := writeCache(cachePath, track); err != nil {
		return Track{}, err
	}
	return track, nil
}

func readCache(path, digest string) (Track, bool) {
	blob, err := os.ReadFile(path)
	if err != nil {
		return Track{}, false
	}
	var t Track
	if err := json.Unmarshal(blob, &t); err != nil {
		return Track{}, false
	}
	if !t.Complete || t.Digest != digest {
		return Track{}, false
	}
	return t, true
}

// writeCache writes atomically so a crash can never leave a complete index
// whose payload was only partially written.
func writeCache(path string, t Track) error {
	blob, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return fmt.Errorf("scan: marshal index: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, blob, 0o644); err != nil {
		return fmt.Errorf("scan: write index: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("scan: commit index: %w", err)
	}
	return nil
}
